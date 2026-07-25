package airplay2

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
)

func TestBuildEncryptedRTPPacketFormat(t *testing.T) {
	key := make([]byte, chacha20poly1305.KeySize)
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		t.Fatalf("chacha20poly1305.New() error = %v", err)
	}
	payload := []byte{1, 2, 3, 4}
	packet, err := buildEncryptedRTPPacket(aead, 0x1234, 0x01020304, 0xaabbccdd, 96, payload, true)
	if err != nil {
		t.Fatalf("buildEncryptedRTPPacket() error = %v", err)
	}

	if len(packet) != 12+len(payload)+16+8 {
		t.Fatalf("packet len = %d", len(packet))
	}
	if packet[0] != 0x80 || packet[1] != 0xe0 {
		t.Fatalf("RTP header first bytes = %02x %02x", packet[0], packet[1])
	}
	if got := binary.BigEndian.Uint16(packet[2:4]); got != 0x1234 {
		t.Fatalf("seq = %#x", got)
	}
	if got := binary.BigEndian.Uint32(packet[4:8]); got != 0x01020304 {
		t.Fatalf("timestamp = %#x", got)
	}
	if got := binary.BigEndian.Uint32(packet[8:12]); got != 0xaabbccdd {
		t.Fatalf("ssrc = %#x", got)
	}
	nonce := packet[len(packet)-8:]
	wantNonce := []byte{0x34, 0x12, 0, 0, 0, 0, 0, 0}
	for i := range wantNonce {
		if nonce[i] != wantNonce[i] {
			t.Fatalf("nonce = %x, want %x", nonce, wantNonce)
		}
	}
}

func TestBuildPTPSyncPacket(t *testing.T) {
	packet := buildPTPSyncPacket(7, 1000, 2_500_000_000, 1352, 0x0102030405060708, true)
	if packet[0] != 0x90 || packet[1] != 0xd7 {
		t.Fatalf("header = %02x %02x", packet[0], packet[1])
	}
	if got := binary.BigEndian.Uint16(packet[2:4]); got != 7 {
		t.Fatalf("seq = %d", got)
	}
	if got := binary.BigEndian.Uint32(packet[4:8]); got != 1000 {
		t.Fatalf("current RTP = %d", got)
	}
	if got := binary.BigEndian.Uint32(packet[8:12]); got != 2 {
		t.Fatalf("PTP seconds = %d", got)
	}
	if got := binary.BigEndian.Uint32(packet[16:20]); got != 1352 {
		t.Fatalf("next RTP = %d", got)
	}
	if got := binary.BigEndian.Uint64(packet[20:28]); got != 0x0102030405060708 {
		t.Fatalf("clock id = %#x", got)
	}
}

func TestStreamALACS16LEReaderReportsProgress(t *testing.T) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EPERM) {
			t.Skipf("sandbox does not permit UDP sockets: %v", err)
		}
		t.Fatalf("ListenUDP sender error = %v", err)
	}
	defer conn.Close()

	receiver, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP receiver error = %v", err)
	}
	defer receiver.Close()

	cfg := DefaultAudioConfig()
	cfg.SampleRate = 44100
	cfg.Channels = 2
	cfg.FramesPerPacket = 2
	cfg.SHK = make([]byte, chacha20poly1305.KeySize)
	var progress []StreamStats
	cfg.Progress = func(stats StreamStats) {
		progress = append(progress, stats)
	}
	pcm := []byte{
		0x00, 0x00,
		0xff, 0x7f,
		0x00, 0x00,
		0x00, 0x00,
	}

	stats, err := StreamALACS16LEReader(context.Background(), conn, receiver.LocalAddr().(*net.UDPAddr), nil, nil, bytes.NewReader(pcm), cfg, nil)
	if err != nil {
		t.Fatalf("StreamALACS16LEReader() error = %v", err)
	}
	if stats.Packets != 1 {
		t.Fatalf("packets = %d, want 1", stats.Packets)
	}
	if stats.LastMaxAbs != 32767 {
		t.Fatalf("last max abs = %d, want 32767", stats.LastMaxAbs)
	}
	if len(progress) != 1 {
		t.Fatalf("progress calls = %d, want 1", len(progress))
	}
	if progress[0].Packets != 1 || progress[0].LastMaxAbs != 32767 {
		t.Fatalf("progress = %+v, want packet stats with last max 32767", progress[0])
	}
}

func TestPacketPacerWaitsForPacketDuration(t *testing.T) {
	pacer := newPacketPacer(AudioConfig{SampleRate: 1000, FramesPerPacket: 50})
	start := time.Now()
	if !pacer.Wait(context.Background()) {
		t.Fatal("Wait() returned false")
	}
	if elapsed := time.Since(start); elapsed < 30*time.Millisecond {
		t.Fatalf("Wait() elapsed = %v, want at least 30ms", elapsed)
	}
}

func BenchmarkBuildEncryptedRTPPacket(b *testing.B) {
	key := make([]byte, chacha20poly1305.KeySize)
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		b.Fatal(err)
	}
	payload := make([]byte, 1412)
	wireBuf := make([]byte, 12+len(payload)+chacha20poly1305.Overhead+8)
	nonce12Buf := make([]byte, chacha20poly1305.NonceSize)
	aadBuf := make([]byte, 8)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_, _ = buildEncryptedRTPPacketInto(wireBuf, aead, uint16(i), uint32(i*352), uint32(0x12345678), uint8(96), payload, i == 0, nonce12Buf, aadBuf)
	}
}

