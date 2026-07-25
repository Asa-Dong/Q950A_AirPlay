package mdns

import "testing"

func TestBrowseStateIgnoresRecordsForUnrequestedServices(t *testing.T) {
	state := newBrowseState([]string{"_airplay._tcp.local.", "_raop._tcp.local."})
	airPlayService := "_airplay._tcp.local."
	airPlayInstance := "Samsung Soundbar Q950A._airplay._tcp.local."
	spotifyInstance := "Ai8dz+ACQr0lm8vIq+g0lb0VDgA=._spotify-connect._tcp.local."

	state.addMessage(message{records: []resourceRecord{
		{Type: typePTR, Name: airPlayService, PTR: airPlayInstance},
		{Type: typeSRV, Name: airPlayInstance, SRV: srvRecord{Port: 7000, Target: "soundbar.local."}},
		{Type: typeSRV, Name: spotifyInstance, SRV: srvRecord{Port: 58389, Target: "soundbar.local."}},
	}})

	services := state.services()
	if len(services) != 1 {
		t.Fatalf("services = %#v, want only the requested AirPlay service", services)
	}
	if got := services[0].Instance; got != trimDot(airPlayInstance) {
		t.Fatalf("instance = %q, want %q", got, trimDot(airPlayInstance))
	}
}
