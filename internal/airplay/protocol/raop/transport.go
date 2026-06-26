package raop

import (
	"strconv"
	"strings"
)

type Transport struct {
	Raw         string
	Protocol    string
	Session     string
	ServerPort  int
	ControlPort int
	TimingPort  int
	Mode        string
}

func ParseTransport(raw string) *Transport {
	t := &Transport{Raw: raw}
	parts := strings.Split(raw, ";")
	if len(parts) > 0 {
		t.Protocol = strings.TrimSpace(parts[0])
	}
	for _, part := range parts[1:] {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch key {
		case "server_port":
			t.ServerPort = atoi(value)
		case "control_port":
			t.ControlPort = atoi(value)
		case "timing_port":
			t.TimingPort = atoi(value)
		case "mode":
			t.Mode = value
		}
	}
	return t
}

func atoi(v string) int {
	n, _ := strconv.Atoi(v)
	return n
}
