package audio

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestPipeSinkArgs(t *testing.T) {
	got := pipeSinkArgs("airplay_q950a", "Samsung Q950A AirPlay", "/tmp/airplay_q950a.pcm", StreamConfig{SampleRate: 44100, Channels: 2, Latency: time.Second})
	want := []string{
		"load-module",
		"module-pipe-sink",
		"sink_name=airplay_q950a",
		"file=/tmp/airplay_q950a.pcm",
		"format=s16le",
		"rate=44100",
		"channels=2",
		"latency_msec=1000",
		"channel_map=front-left,front-right",
		`sink_properties=device.description="Samsung Q950A AirPlay"`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args mismatch:\n got: %#v\nwant: %#v", got, want)
	}
}

func TestPipePathForSink(t *testing.T) {
	if got, want := pipePathForSink("airplay_q950a"), "/tmp/airplay_q950a.pcm"; got != want {
		t.Fatalf("pipePathForSink()=%q, want %q", got, want)
	}
}

func TestFIFOReaderReturnsSilenceWhenNoWriterHasAudio(t *testing.T) {
	path := filepath.Join(t.TempDir(), "capture.pcm")
	if err := recreateFIFO(path); err != nil {
		t.Fatal(err)
	}
	reader, err := openFIFOForRead(context.Background(), path, StreamConfig{SampleRate: 44100, Channels: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()

	buf := make([]byte, 352*2*2)
	start := time.Now()
	n, err := reader.Read(buf)
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	if n != len(buf) {
		t.Fatalf("Read() bytes = %d, want %d", n, len(buf))
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("Read() blocked for %v", elapsed)
	}
	for i, b := range buf {
		if b != 0 {
			t.Fatalf("buf[%d] = %d, want 0", i, b)
		}
	}
}

func TestParseSinkVolumePercent(t *testing.T) {
	out := "Volume: front-left: 19661 / 30% / -31.37 dB,   front-right: 19661 / 30% / -31.37 dB\n"
	got, err := parseSinkVolumePercent(out)
	if err != nil {
		t.Fatal(err)
	}
	if got != 30 {
		t.Fatalf("percent = %d, want 30", got)
	}
}
