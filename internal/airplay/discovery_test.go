package airplay

import "testing"

func TestCleanDeviceName(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"Samsung Soundbar Q950A._airplay._tcp.local", "Samsung Soundbar Q950A"},
		{"7C0A3F9D9A32@Samsung Soundbar Q950A._raop._tcp.local", "Samsung Soundbar Q950A"},
		{"7C0A3F9D9A32@Samsung Soundbar Q950A", "Samsung Soundbar Q950A"},
		{"Samsung", "Samsung"},
		{"  Living Room.local  ", "Living Room"},
	}

	for _, tt := range tests {
		got := CleanDeviceName(tt.input)
		if got != tt.want {
			t.Errorf("CleanDeviceName(%q) = %q; want %q", tt.input, got, tt.want)
		}
	}
}
