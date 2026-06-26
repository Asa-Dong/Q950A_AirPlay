package airplay

import (
	"net"
	"testing"
)

func TestClockIDFromMAC(t *testing.T) {
	mac := net.HardwareAddr{0x58, 0x02, 0x05, 0xb4, 0x7e, 0xb0}
	if got, want := clockIDFromMAC(mac), uint64(0x580205b47eb00008); got != want {
		t.Fatalf("clockIDFromMAC()=%016x, want %016x", got, want)
	}
}

func TestBuildSetupPhase1RequiresPTPMetadata(t *testing.T) {
	_, err := buildSetupPhase1(setupPhase1Options{
		TimingProtocol: "PTP",
		DeviceID:       "58:02:05:B4:7E:B0",
		SessionUUID:    "00000000-0000-4000-8000-000000000000",
	})
	if err == nil {
		t.Fatal("expected missing local IP/MAC/groupUUID to fail")
	}
}
