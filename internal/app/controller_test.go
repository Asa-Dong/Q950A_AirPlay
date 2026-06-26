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
