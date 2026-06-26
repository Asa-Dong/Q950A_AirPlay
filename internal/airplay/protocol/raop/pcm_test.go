package raop

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestS16LEToL16BE(t *testing.T) {
	src := []byte{0x34, 0x12, 0xcd, 0xab}
	dst := make([]byte, len(src))
	s16LEToL16BE(dst, src)
	if !bytes.Equal(dst, []byte{0x12, 0x34, 0xab, 0xcd}) {
		t.Fatalf("converted bytes = %x", dst)
	}
}

func TestMaxAbsS16LE(t *testing.T) {
	src := []byte{
		0x00, 0x00,
		0x01, 0x00,
		0xff, 0xff,
		0x00, 0x80,
	}
	if got := maxAbsS16LE(src); got != 32768 {
		t.Fatalf("maxAbsS16LE = %d", got)
	}
}

func TestBuildRTPPacket(t *testing.T) {
	packet := buildRTPPacket(
		0x1234,
		0x01020304,
		0xaabbccdd,
		96,
		[]byte{0x00, 0x01, 0x00, 0x02},
		true,
	)
	if packet[0] != 0x80 || packet[1] != 96|0x80 {
		t.Fatalf("bad RTP header: %x", packet[:2])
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
	if !bytes.Equal(packet[12:], []byte{0x00, 0x01, 0x00, 0x02}) {
		t.Fatalf("payload = %x", packet[12:])
	}
}

func TestBuildSyncPacket(t *testing.T) {
	packet := buildSyncPacket(0x1234, 0x01020304, 0x1112131415161718, true)
	if packet[0] != 0x90 || packet[1] != 0xd4 {
		t.Fatalf("bad sync header: %x", packet[:2])
	}
	if got := binary.BigEndian.Uint16(packet[2:4]); got != 0x1234 {
		t.Fatalf("seq = %#x", got)
	}
	if got := binary.BigEndian.Uint32(packet[4:8]); got != 0x01020304 {
		t.Fatalf("playback timestamp = %#x", got)
	}
	if got := binary.BigEndian.Uint64(packet[8:16]); got != 0x1112131415161718 {
		t.Fatalf("ntp = %#x", got)
	}
	if got := binary.BigEndian.Uint32(packet[16:20]); got != 0x01020304 {
		t.Fatalf("rtp timestamp = %#x", got)
	}
}
