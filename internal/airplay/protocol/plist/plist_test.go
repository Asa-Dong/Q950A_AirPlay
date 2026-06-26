package plist

import (
	"bytes"
	"reflect"
	"testing"
)

func TestEncodeParseRoundTrip(t *testing.T) {
	input := Dict{
		"deviceID":       "AA:BB:CC:DD:EE:FF",
		"eventPort":      uint64(54321),
		"groupLeader":    false,
		"shk":            Data(bytes.Repeat([]byte{0x42}, 32)),
		"timingProtocol": "PTP",
		"streams": Array{
			Dict{
				"type":                    uint64(96),
				"audioFormat":             uint64(0x40000),
				"audioMode":               "default",
				"sr":                      uint64(44100),
				"isMedia":                 true,
				"supportsDynamicStreamID": false,
			},
		},
	}

	encoded, err := Encode(input)
	if err != nil {
		t.Fatalf("Encode() error = %v", err)
	}
	if !bytes.HasPrefix(encoded, []byte("bplist00")) {
		t.Fatalf("encoded plist header = %q", encoded[:8])
	}

	got, err := Parse(encoded)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	root := got.(map[string]any)
	if root["deviceID"] != "AA:BB:CC:DD:EE:FF" {
		t.Fatalf("deviceID = %v", root["deviceID"])
	}
	if root["eventPort"] != int64(54321) {
		t.Fatalf("eventPort = %T %v", root["eventPort"], root["eventPort"])
	}
	if !reflect.DeepEqual(root["shk"], bytes.Repeat([]byte{0x42}, 32)) {
		t.Fatalf("shk did not round trip")
	}
	streams := root["streams"].([]any)
	stream := streams[0].(map[string]any)
	if stream["audioFormat"] != int64(0x40000) {
		t.Fatalf("audioFormat = %T %v", stream["audioFormat"], stream["audioFormat"])
	}
}

func TestEncodeParseUTF16String(t *testing.T) {
	encoded, err := Encode(Dict{"name": "客厅"})
	if err != nil {
		t.Fatalf("Encode() error = %v", err)
	}
	got, err := Parse(encoded)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	root := got.(map[string]any)
	if root["name"] != "客厅" {
		t.Fatalf("name = %v", root["name"])
	}
}

func TestParseSmallIntegersAreUnsigned(t *testing.T) {
	encoded, err := Encode(Dict{"eventPort": uint64(48927)})
	if err != nil {
		t.Fatalf("Encode() error = %v", err)
	}
	got, err := Parse(encoded)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	root := got.(map[string]any)
	if root["eventPort"] != int64(48927) {
		t.Fatalf("eventPort = %T %v", root["eventPort"], root["eventPort"])
	}
}

func TestParseRejectsNonBinaryPlist(t *testing.T) {
	if _, err := Parse([]byte("<plist></plist>")); err == nil {
		t.Fatal("Parse() succeeded for XML plist")
	}
}
