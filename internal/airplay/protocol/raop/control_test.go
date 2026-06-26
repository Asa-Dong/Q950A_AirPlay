package raop

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestPacketHistoryStoresAndGetsBySequence(t *testing.T) {
	history := NewPacketHistory()
	packet := buildRTPPacket(0x1234, 0, 1, 96, []byte{1, 2, 3}, false)
	history.Store(packet)

	got, ok := history.Get(0x1234)
	if !ok {
		t.Fatal("stored packet not found")
	}
	if !bytes.Equal(got, packet) {
		t.Fatalf("packet = %x, want %x", got, packet)
	}
	got[0] ^= 0xff
	gotAgain, ok := history.Get(0x1234)
	if !ok {
		t.Fatal("stored packet not found after copy mutation")
	}
	if gotAgain[0] != packet[0] {
		t.Fatal("PacketHistory returned mutable internal slice")
	}
}

func TestParseRetransmitRequest(t *testing.T) {
	reqBytes := []byte{0x80, 0x55, 0x00, 0x01, 0, 0, 0, 0, 0x12, 0x34, 0x00, 0x03}
	req, ok := parseRetransmitRequest(reqBytes)
	if !ok {
		t.Fatal("parseRetransmitRequest failed")
	}
	if req.firstSequence != 0x1234 || req.count != 3 {
		t.Fatalf("request = %#v", req)
	}
}

func TestBuildRetransmitResponse(t *testing.T) {
	original := buildRTPPacket(0x1234, 0x01020304, 0xaabbccdd, 96, []byte{1, 2}, false)
	resp := buildRetransmitResponse(original)
	if resp[0] != 0x80 || resp[1] != 0x80|86 {
		t.Fatalf("bad retransmit header: %x", resp[:2])
	}
	if got := binary.BigEndian.Uint16(resp[2:4]); got != 0x1234 {
		t.Fatalf("response sequence = %#x", got)
	}
	if !bytes.Equal(resp[4:], original) {
		t.Fatalf("response packet = %x, want %x", resp[4:], original)
	}
}
