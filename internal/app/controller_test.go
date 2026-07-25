package app

import (
	"testing"
	"time"
)

func TestResumeMonitorTriggersAfterIdleAudioResumes(t *testing.T) {
	monitor := newResumeMonitor(15 * time.Second)
	now := time.Unix(100, 0)

	if _, ok := monitor.Observe(120, now); ok {
		t.Fatal("initial audio triggered reconnect")
	}
	if _, ok := monitor.Observe(0, now.Add(time.Second)); ok {
		t.Fatal("silence start triggered reconnect")
	}
	if _, ok := monitor.Observe(80, now.Add(5*time.Second)); ok {
		t.Fatal("short silence triggered reconnect")
	}

	if _, ok := monitor.Observe(0, now.Add(10*time.Second)); ok {
		t.Fatal("second silence start triggered reconnect")
	}
	idleFor, ok := monitor.Observe(90, now.Add(30*time.Second))
	if !ok {
		t.Fatal("audio resume after idle did not trigger reconnect")
	}
	if idleFor != 20*time.Second {
		t.Fatalf("idle duration = %v, want 20s", idleFor)
	}
}

func TestResumeMonitorDoesNotTriggerBeforeAnyAudio(t *testing.T) {
	monitor := newResumeMonitor(15 * time.Second)
	now := time.Unix(100, 0)

	if _, ok := monitor.Observe(0, now); ok {
		t.Fatal("initial silence triggered reconnect")
	}
	if _, ok := monitor.Observe(0, now.Add(time.Minute)); ok {
		t.Fatal("continued initial silence triggered reconnect")
	}
	if _, ok := monitor.Observe(100, now.Add(2*time.Minute)); ok {
		t.Fatal("first audio after initial silence triggered reconnect")
	}
}

func TestClampPercent(t *testing.T) {
	tests := []struct {
		percent int
		want    int
	}{
		{percent: -1, want: 0},
		{percent: 0, want: 0},
		{percent: 30, want: 30},
		{percent: 100, want: 100},
		{percent: 150, want: 100},
	}
	for _, tt := range tests {
		if got := clampPercent(tt.percent); got != tt.want {
			t.Fatalf("clampPercent(%d) = %v, want %v", tt.percent, got, tt.want)
		}
	}
}

func TestVolumePercentToDB(t *testing.T) {
	tests := []struct {
		percent int
		wantDB  float64
	}{
		{percent: -10, wantDB: -144.0},
		{percent: 0, wantDB: -144.0},
		{percent: 100, wantDB: 0.0},
		{percent: 120, wantDB: 0.0},
	}
	for _, tt := range tests {
		got := VolumePercentToDB(tt.percent)
		if got != tt.wantDB {
			t.Fatalf("VolumePercentToDB(%d) = %v, want %v", tt.percent, got, tt.wantDB)
		}
	}
	// Check 50% system volume gives ~ -6.19 dB (which maps to 50% soundbar display volume)
	got50 := VolumePercentToDB(50)
	if got50 < -6.25 || got50 > -6.10 {
		t.Fatalf("VolumePercentToDB(50) = %v, want ~ -6.19", got50)
	}
}

func TestVolumeDBToPercent(t *testing.T) {
	tests := []struct {
		db          float64
		wantPercent int
	}{
		{db: -144.0, wantPercent: 0},
		{db: -30.0, wantPercent: 0},
		{db: 0.0, wantPercent: 100},
		{db: -6.18898, wantPercent: 50},
		{db: -12.4559, wantPercent: 20},
	}
	for _, tt := range tests {
		got := VolumeDBToPercent(tt.db)
		if got != tt.wantPercent {
			t.Fatalf("VolumeDBToPercent(%v) = %d, want %d", tt.db, got, tt.wantPercent)
		}
	}
}

func TestInitialVolumePercent(t *testing.T) {
	tests := []struct {
		configured int
		observed   int
		want       int
	}{
		{configured: 20, observed: 100, want: 20},
		{configured: 100, observed: 100, want: 100},
		{configured: 20, observed: 65, want: 65},
		{configured: 20, observed: 0, want: 0},
	}
	for _, tt := range tests {
		if got := initialVolumePercent(tt.configured, tt.observed); got != tt.want {
			t.Fatalf("initialVolumePercent(%d, %d) = %d, want %d", tt.configured, tt.observed, got, tt.want)
		}
	}
}
