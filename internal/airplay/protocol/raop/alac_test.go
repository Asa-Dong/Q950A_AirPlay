package raop

import (
	"testing"
)

func TestALACEscapeEncoderStereoPacket(t *testing.T) {
	encoder, err := NewALACEscapeEncoder(44100, 2, 352)
	if err != nil {
		t.Fatal(err)
	}
	pcm := make([]byte, 352*2*2)
	pcm[0] = 0x34
	pcm[1] = 0x12
	pcm[2] = 0xcd
	pcm[3] = 0xab

	packet, err := encoder.EncodeS16LE(pcm)
	if err != nil {
		t.Fatal(err)
	}
	if len(packet) != 1412 {
		t.Fatalf("packet length = %d, want 1412", len(packet))
	}
	reader := newTestBitReader(packet)
	if got := reader.read(3); got != 1 {
		t.Fatalf("element type = %d, want 1", got)
	}
	if got := reader.read(4); got != 0 {
		t.Fatalf("element tag = %d, want 0", got)
	}
	if got := reader.read(12); got != 0 {
		t.Fatalf("escape zero header = %d, want 0", got)
	}
	if got := reader.read(4); got != 1 {
		t.Fatalf("escape flags = %d, want 1", got)
	}
	if got := reader.read(16); got != 0x1234 {
		t.Fatalf("left sample = %#x, want 0x1234", got)
	}
	if got := reader.read(16); got != 0xabcd {
		t.Fatalf("right sample = %#x, want 0xabcd", got)
	}
}

func TestALACEscapeEncoderRejectsWrongPacketSize(t *testing.T) {
	encoder, err := NewALACEscapeEncoder(44100, 2, 352)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := encoder.EncodeS16LE([]byte{0x00}); err == nil {
		t.Fatal("EncodeS16LE accepted short PCM packet")
	}
}

func TestALACEscapeEncoderMonoPacket(t *testing.T) {
	encoder, err := NewALACEscapeEncoder(44100, 1, 352)
	if err != nil {
		t.Fatal(err)
	}
	pcm := make([]byte, 352*2)
	pcm[0] = 0x34
	pcm[1] = 0x12

	packet, err := encoder.EncodeS16LE(pcm)
	if err != nil {
		t.Fatal(err)
	}
	if len(packet) != 708 {
		t.Fatalf("packet length = %d, want 708", len(packet))
	}
	reader := newTestBitReader(packet)
	if got := reader.read(3); got != 0 {
		t.Fatalf("element type = %d, want 0", got)
	}
	if got := reader.read(4); got != 0 {
		t.Fatalf("element tag = %d, want 0", got)
	}
	if got := reader.read(12); got != 0 {
		t.Fatalf("escape zero header = %d, want 0", got)
	}
	if got := reader.read(4); got != 1 {
		t.Fatalf("escape flags = %d, want 1", got)
	}
	if got := reader.read(16); got != 0x1234 {
		t.Fatalf("sample = %#x, want 0x1234", got)
	}
}

type testBitReader struct {
	buf    []byte
	bitPos int
}

func newTestBitReader(buf []byte) *testBitReader {
	return &testBitReader{buf: buf}
}

func (r *testBitReader) read(bits int) uint32 {
	var value uint32
	for i := 0; i < bits; i++ {
		byteIndex := r.bitPos / 8
		bitIndex := 7 - (r.bitPos % 8)
		value <<= 1
		value |= uint32((r.buf[byteIndex] >> uint(bitIndex)) & 1)
		r.bitPos++
	}
	return value
}
