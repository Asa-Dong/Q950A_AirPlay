package raop

import (
	"encoding/binary"
	"testing"
	"time"
)

func TestTimingResponse(t *testing.T) {
	var req [32]byte
	req[0] = 0x80
	req[1] = timingRequestPayloadType | 0x80
	req[2] = 0x12
	req[3] = 0x34
	binary.BigEndian.PutUint64(req[24:32], 0x0102030405060708)

	resp, ok := timingResponse(req[:], time.Unix(1, 500_000_000))
	if !ok {
		t.Fatal("expected timing request to parse")
	}
	if resp[0] != 0x80 || resp[1] != timingResponsePayloadType|0x80 {
		t.Fatalf("unexpected response header: %02x %02x", resp[0], resp[1])
	}
	if resp[2] != 0x12 || resp[3] != 0x34 {
		t.Fatalf("sequence was not echoed: %02x %02x", resp[2], resp[3])
	}
	if got := binary.BigEndian.Uint64(resp[8:16]); got != 0x0102030405060708 {
		t.Fatalf("reference timestamp = %#x", got)
	}
	if got := binary.BigEndian.Uint64(resp[16:24]); got == 0 {
		t.Fatal("receive timestamp is zero")
	}
	if got := binary.BigEndian.Uint64(resp[24:32]); got == 0 {
		t.Fatal("send timestamp is zero")
	}
}

func TestTimingResponseRejectsOtherPayload(t *testing.T) {
	req := make([]byte, 32)
	req[0] = 0x80
	req[1] = 96
	if _, ok := timingResponse(req, time.Now()); ok {
		t.Fatal("expected non-timing payload to be ignored")
	}
}
