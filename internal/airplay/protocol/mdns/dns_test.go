package mdns

import (
	"net"
	"testing"
)

func TestBuildPTRQuery(t *testing.T) {
	query, err := buildPTRQuery([]string{"_raop._tcp"}, true)
	if err != nil {
		t.Fatalf("buildPTRQuery() error = %v", err)
	}
	if len(query) < 12 {
		t.Fatalf("query too short: %d", len(query))
	}
	if got := int(query[5]); got != 1 {
		t.Fatalf("QDCOUNT low byte = %d, want 1", got)
	}
}

func TestParseMessage(t *testing.T) {
	msg := testDNSMessage()
	parsed, err := parseMessage(msg)
	if err != nil {
		t.Fatalf("parseMessage() error = %v", err)
	}
	if len(parsed.records) != 4 {
		t.Fatalf("records = %d, want 4", len(parsed.records))
	}
	if parsed.records[0].PTR != "7C0A3F9D9A32@Samsung Soundbar Q950A._raop._tcp.local." {
		t.Fatalf("PTR = %q", parsed.records[0].PTR)
	}
	if parsed.records[1].SRV.Port != 7000 {
		t.Fatalf("SRV port = %d, want 7000", parsed.records[1].SRV.Port)
	}
	if parsed.records[2].TXT[0] != "cn=0,1,2,3" {
		t.Fatalf("TXT[0] = %q", parsed.records[2].TXT[0])
	}
	if !parsed.records[3].IP.Equal(net.IPv4(192, 168, 1, 50)) {
		t.Fatalf("A = %s", parsed.records[3].IP)
	}
}

func testDNSMessage() []byte {
	var msg []byte
	msg = appendUint16(msg, 0)
	msg = appendUint16(msg, 0x8400)
	msg = appendUint16(msg, 0)
	msg = appendUint16(msg, 4)
	msg = appendUint16(msg, 0)
	msg = appendUint16(msg, 0)

	service, _ := encodeName("_raop._tcp.local.")
	instance, _ := encodeName("7C0A3F9D9A32@Samsung Soundbar Q950A._raop._tcp.local.")
	host, _ := encodeName("Samsung-Soundbar.local.")

	msg = appendRRHeader(msg, service, typePTR, len(instance))
	msg = append(msg, instance...)

	srvData := appendUint16(nil, 0)
	srvData = appendUint16(srvData, 0)
	srvData = appendUint16(srvData, 7000)
	srvData = append(srvData, host...)
	msg = appendRRHeader(msg, instance, typeSRV, len(srvData))
	msg = append(msg, srvData...)

	txtData := txtBytes("cn=0,1,2,3", "et=0,3,5", "tp=UDP")
	msg = appendRRHeader(msg, instance, typeTXT, len(txtData))
	msg = append(msg, txtData...)

	msg = appendRRHeader(msg, host, typeA, 4)
	msg = append(msg, 192, 168, 1, 50)
	return msg
}

func appendRRHeader(msg []byte, name []byte, rrType uint16, rdLen int) []byte {
	msg = append(msg, name...)
	msg = appendUint16(msg, rrType)
	msg = appendUint16(msg, classIN)
	msg = append(msg, 0, 0, 0, 120)
	msg = appendUint16(msg, uint16(rdLen))
	return msg
}

func txtBytes(items ...string) []byte {
	var out []byte
	for _, item := range items {
		out = append(out, byte(len(item)))
		out = append(out, item...)
	}
	return out
}
