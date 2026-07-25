package audio

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type StreamConfig struct {
	SampleRate int
	Channels   int
	Latency    time.Duration
}

type Sink struct {
	Name        string
	MonitorName string
	ModuleID    string
	PipePath    string
	Created     bool
}

type Capture struct {
	Reader io.ReadCloser
	wait   func() error
	once   sync.Once
	err    error
}

func (c *Capture) Close() error {
	if c == nil || c.Reader == nil {
		return nil
	}
	return c.Reader.Close()
}

func (c *Capture) Wait() error {
	if c == nil || c.wait == nil {
		return nil
	}
	c.once.Do(func() {
		c.err = c.wait()
	})
	return c.err
}

type PulseBackend struct {
	SinkName             string
	SinkDescription      string
	SinkLatency          time.Duration
	DefaultVolumePercent int
	Log                  *slog.Logger
}

func (b PulseBackend) EnsureSink(ctx context.Context) (Sink, error) {
	name := b.SinkName
	if name == "" {
		return Sink{}, fmt.Errorf("audio: sink name is required")
	}
	description := b.SinkDescription
	if description == "" {
		description = name
	}
	// Earlier versions used pw-loopback here. Its playback side is
	// automatically linked to the default physical output, which mirrors this
	// sink to the computer speakers as well as to the AirPlay capture.  Stop a
	// leftover instance during upgrade before creating the capture-only sink.
	killExistingLoopback(name)

	volumePercent := b.defaultVolumePercent()
	if moduleID, moduleName, _, ok := b.appSinkModule(ctx, name); ok {
		if percent, err := b.SinkVolumePercent(ctx, name); err == nil && percent > 0 && percent <= 100 {
			volumePercent = InitialVolumePercent(b.defaultVolumePercent(), percent)
		}
		b.logger().Info("recreating app-owned virtual output as pipe sink", "sink", name, "module", moduleID, "type", moduleName)
		if err := b.unloadModule(ctx, moduleID); err != nil {
			return Sink{}, err
		}
	}

	// module-pipe-sink writes directly to our capture FIFO.  In particular, it
	// has no playback node that PipeWire can route to the physical speakers.
	pipePath := pipePathForSink(name)
	if err := recreateFIFO(pipePath); err != nil {
		return Sink{}, err
	}

	cfg := StreamConfig{SampleRate: 44100, Channels: 2, Latency: b.SinkLatency}
	out, err := b.runOutput(ctx, "pactl", pipeSinkArgs(name, description, pipePath, cfg)...)
	if err != nil {
		_ = os.Remove(pipePath)
		return Sink{}, err
	}
	moduleID := strings.TrimSpace(string(out))
	if moduleID == "" {
		_ = os.Remove(pipePath)
		return Sink{}, fmt.Errorf("audio: pactl load-module returned empty module id")
	}

	sink := Sink{
		Name:        name,
		MonitorName: name + ".monitor",
		ModuleID:    moduleID,
		PipePath:    pipePath,
		Created:     true,
	}
	if err := b.prepareSink(ctx, sink, volumePercent); err != nil {
		_ = b.unloadModule(ctx, moduleID)
		_ = os.Remove(pipePath)
		return Sink{}, err
	}
	return sink, nil
}

func killExistingLoopback(name string) {
	out, err := exec.Command("pgrep", "-f", "pw-loopback.*"+name).Output()
	if err != nil || len(out) == 0 {
		return
	}
	pids := strings.Fields(string(out))
	for _, pidStr := range pids {
		if pid, err := strconv.Atoi(pidStr); err == nil && pid != os.Getpid() {
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
	}
}

func (b PulseBackend) UnloadSink(ctx context.Context, sink Sink) error {
	killExistingLoopback(sink.Name)
	if sink.Created && sink.ModuleID != "" {
		if err := b.unloadModule(ctx, sink.ModuleID); err != nil {
			return err
		}
	}
	if sink.PipePath != "" {
		_ = os.Remove(sink.PipePath)
	}
	return nil
}

func (b PulseBackend) SetDefaultSink(ctx context.Context, sinkName string) error {
	if sinkName == "" {
		return fmt.Errorf("audio: sink name is required")
	}
	if _, err := b.runOutput(ctx, "pactl", "set-default-sink", sinkName); err != nil {
		return err
	}
	return b.moveExistingSinkInputs(ctx, sinkName)
}

func (b PulseBackend) DefaultSink(ctx context.Context) (string, error) {
	out, err := b.runOutput(ctx, "pactl", "info")
	if err != nil {
		return "", err
	}
	scanner := bufio.NewScanner(bytes.NewReader(out))
	for scanner.Scan() {
		line := scanner.Text()
		if value, ok := strings.CutPrefix(line, "Default Sink:"); ok {
			return strings.TrimSpace(value), nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("audio: default sink not found")
}

func (b PulseBackend) PhysicalDefaultSink(ctx context.Context) (string, error) {
	current, err := b.DefaultSink(ctx)
	if err != nil {
		return "", err
	}
	appSink := b.SinkName
	if appSink == "" {
		appSink = "airplay_q950a"
	}
	if current != "" && current != appSink {
		return current, nil
	}
	out, err := b.runOutput(ctx, "pactl", "list", "short", "sinks")
	if err != nil {
		return "", err
	}
	scanner := bufio.NewScanner(bytes.NewReader(out))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) >= 2 {
			name := fields[1]
			if name != appSink && !strings.Contains(name, "airplay") {
				return name, nil
			}
		}
	}
	return "", nil
}

func (b PulseBackend) SinkVolumePercent(ctx context.Context, sinkName string) (int, error) {
	if sinkName == "" {
		return 0, fmt.Errorf("audio: sink name is required")
	}
	out, err := b.runOutput(ctx, "pactl", "get-sink-volume", sinkName)
	if err != nil {
		return 0, err
	}
	percent, err := parseSinkVolumePercent(string(out))
	if err != nil {
		return 0, err
	}
	return percent, nil
}

func (b PulseBackend) SetSinkVolumePercent(ctx context.Context, sinkName string, percent int) error {
	if sinkName == "" {
		return fmt.Errorf("audio: sink name is required")
	}
	percent = clampVolumePercent(percent)
	_, err := b.runOutput(ctx, "pactl", "set-sink-volume", sinkName, strconv.Itoa(percent)+"%")
	return err
}

// ActivateAndSetVolume plays silence into a pipe sink to transition it from
// SUSPENDED to RUNNING, which allows pactl set-sink-volume to take effect.
// It returns a cleanup function that MUST be called to stop the activation
// stream. The caller should switch the default sink while the activation is
// still active, then call the returned function to clean up.
func (b PulseBackend) ActivateAndSetVolume(ctx context.Context, sinkName string, percent int) func() {
	percent = clampVolumePercent(percent)
	noop := func() {}

	pacatPath, err := exec.LookPath("pacat")
	if err != nil {
		_ = b.SetSinkVolumePercent(ctx, sinkName, percent)
		return noop
	}

	// Use a long timeout; the caller controls actual lifetime via the cleanup func.
	activateCtx, cancel := context.WithCancel(ctx)

	cmd := exec.CommandContext(activateCtx, pacatPath, "--playback",
		"--device="+sinkName, "--format=s16le", "--rate=44100", "--channels=2")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		_ = b.SetSinkVolumePercent(ctx, sinkName, percent)
		return noop
	}
	if err := cmd.Start(); err != nil {
		cancel()
		_ = b.SetSinkVolumePercent(ctx, sinkName, percent)
		return noop
	}

	// Feed silence in background goroutine.
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 17640) // 0.1s of stereo s16le 44100Hz
		for {
			if _, err := stdin.Write(buf); err != nil {
				return
			}
		}
	}()

	// Wait for the sink to become RUNNING.
	time.Sleep(150 * time.Millisecond)

	// Set volume – should work now that the sink is RUNNING.
	if err := b.SetSinkVolumePercent(ctx, sinkName, percent); err != nil {
		b.logger().Warn("could not set sink volume during activation", "sink", sinkName, "error", err)
	} else {
		b.logger().Info("set sink volume via activation", "sink", sinkName, "percent", percent)
	}

	return func() {
		cancel()
		_ = stdin.Close()
		<-done
		_ = cmd.Wait()
	}
}

func fifoExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeNamedPipe != 0
}

func (b PulseBackend) StartMonitorCapture(ctx context.Context, sink Sink, cfg StreamConfig) (*Capture, error) {
	if cfg.SampleRate == 0 {
		cfg.SampleRate = 44100
	}
	if cfg.Channels == 0 {
		cfg.Channels = 2
	}
	if sink.PipePath != "" && fifoExists(sink.PipePath) {
		reader, err := openFIFOForRead(ctx, sink.PipePath, cfg)
		if err != nil {
			return nil, err
		}
		b.logger().Info("started pipe sink capture", "sink", sink.Name, "pipe", sink.PipePath, "rate", cfg.SampleRate, "channels", cfg.Channels)
		return &Capture{
			Reader: reader,
			wait: func() error {
				return nil
			},
		}, nil
	}

	monitorName := sink.MonitorName
	if monitorName == "" {
		monitorName = sink.Name + ".monitor"
	}

	parecPath, err := exec.LookPath("parec")
	if err != nil {
		parecPath, err = exec.LookPath("pw-cat")
		if err != nil {
			return nil, fmt.Errorf("audio: neither parec nor pw-cat found for monitor capture: %w", err)
		}
	}

	var cmd *exec.Cmd
	if strings.HasSuffix(parecPath, "pw-cat") {
		cmd = exec.CommandContext(ctx, parecPath, "--record", "--target="+monitorName, "--format=s16", "--rate="+strconv.Itoa(cfg.SampleRate), "--channels="+strconv.Itoa(cfg.Channels))
	} else {
		cmd = exec.CommandContext(ctx, parecPath, "-d", monitorName, "--format=s16le", "--rate="+strconv.Itoa(cfg.SampleRate), "--channels="+strconv.Itoa(cfg.Channels))
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("audio: stdout pipe for parec: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("audio: start parec monitor capture: %w", err)
	}

	b.logger().Info("started parec monitor capture", "sink", sink.Name, "monitor", monitorName, "rate", cfg.SampleRate, "channels", cfg.Channels)
	return &Capture{
		Reader: stdout,
		wait: func() error {
			return cmd.Wait()
		},
	}, nil
}

func pipeSinkArgs(name string, description string, pipePath string, cfg StreamConfig) []string {
	if cfg.SampleRate == 0 {
		cfg.SampleRate = 44100
	}
	if cfg.Channels == 0 {
		cfg.Channels = 2
	}
	if cfg.Latency < 0 {
		cfg.Latency = 0
	}
	latencyMS := int(cfg.Latency.Round(time.Millisecond) / time.Millisecond)
	return []string{
		"load-module",
		"module-pipe-sink",
		"sink_name=" + name,
		"file=" + pipePath,
		"format=s16le",
		"rate=" + strconv.Itoa(cfg.SampleRate),
		"channels=" + strconv.Itoa(cfg.Channels),
		"latency_msec=" + strconv.Itoa(latencyMS),
		"channel_map=front-left,front-right",
		"sink_properties=device.description=" + strconv.Quote(description),
	}
}

func pipePathForSink(name string) string {
	return filepath.Join(os.TempDir(), name+".pcm")
}

func recreateFIFO(path string) error {
	if path == "" {
		return fmt.Errorf("audio: FIFO path is empty")
	}
	_ = os.Remove(path)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		return fmt.Errorf("audio: create FIFO %s: %w", path, err)
	}
	return nil
}

func openFIFOForRead(ctx context.Context, path string, cfg StreamConfig) (io.ReadCloser, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("audio: open FIFO %s: %w", path, err)
	}
	select {
	case <-ctx.Done():
		_ = syscall.Close(fd)
		return nil, ctx.Err()
	default:
	}
	if cfg.SampleRate == 0 {
		cfg.SampleRate = 44100
	}
	if cfg.Channels == 0 {
		cfg.Channels = 2
	}
	keepaliveFD, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("audio: open FIFO keepalive writer %s: %w", path, err)
	}
	return &fifoReader{
		fd:          fd,
		keepaliveFD: keepaliveFD,
		cfg:         cfg,
	}, nil
}

type fifoReader struct {
	fd          int
	keepaliveFD int
	cfg         StreamConfig
	closeOnce   sync.Once
	closeErr    error
}

func (r *fifoReader) Read(p []byte) (int, error) {
	for {
		n, err := syscall.Read(r.fd, p)
		if n > 0 {
			return n, nil
		}
		if err == nil || errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, io.EOF) {
			clear(p)
			// RTP pacing is the single clock for the live stream. Returning a
			// silence frame here keeps the FIFO non-blocking without adding a
			// second delay when the sink has no input.
			return len(p), nil
		}
		return 0, err
	}
}

func (r *fifoReader) Close() error {
	r.closeOnce.Do(func() {
		if err := syscall.Close(r.fd); err != nil {
			r.closeErr = err
		}
		if r.keepaliveFD >= 0 {
			if err := syscall.Close(r.keepaliveFD); err != nil && r.closeErr == nil {
				r.closeErr = err
			}
		}
	})
	return r.closeErr
}

func (b PulseBackend) sinkExists(ctx context.Context, name string) (bool, error) {
	out, err := b.runOutput(ctx, "pactl", "list", "short", "sinks")
	if err != nil {
		return false, err
	}
	scanner := bufio.NewScanner(bytes.NewReader(out))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) >= 2 && fields[1] == name {
			return true, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return false, err
	}
	return false, nil
}

func (b PulseBackend) prepareSink(ctx context.Context, sink Sink, volumePercent int) error {
	deadline := time.Now().Add(2 * time.Second)
	for {
		exists, err := b.sinkExists(ctx, sink.Name)
		if err != nil {
			return err
		}
		if exists {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("audio: sink %q was not created", sink.Name)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := b.runOutput(ctx, "pactl", "set-sink-mute", sink.Name, "0"); err != nil {
		return err
	}
	if err := b.SetSinkVolumePercent(ctx, sink.Name, volumePercent); err != nil {
		return err
	}
	return nil
}

func parseSinkVolumePercent(out string) (int, error) {
	fields := strings.Fields(out)
	for i, field := range fields {
		if field == "/" && i+1 < len(fields) && strings.HasSuffix(fields[i+1], "%") {
			value := strings.TrimSuffix(fields[i+1], "%")
			percent, err := strconv.Atoi(value)
			if err != nil {
				return 0, fmt.Errorf("audio: parse sink volume %q: %w", fields[i+1], err)
			}
			return clampVolumePercent(percent), nil
		}
	}
	return 0, fmt.Errorf("audio: sink volume percentage not found")
}

func (b PulseBackend) defaultVolumePercent() int {
	if b.DefaultVolumePercent <= 0 {
		return 20
	}
	return clampVolumePercent(b.DefaultVolumePercent)
}

func clampVolumePercent(percent int) int {
	if percent < 0 {
		return 0
	}
	if percent > 100 {
		return 100
	}
	return percent
}

// InitialVolumePercent avoids treating PipeWire's synthetic 100% reading for
// module-pipe-sink as the user's requested volume. A real 100% choice is kept.
func InitialVolumePercent(configured, observed int) int {
	configured = clampVolumePercent(configured)
	observed = clampVolumePercent(observed)
	if observed == 100 && configured != 100 {
		return configured
	}
	return observed
}

func (b PulseBackend) appSinkModule(ctx context.Context, sinkName string) (string, string, string, bool) {
	out, err := b.runOutput(ctx, "pactl", "list", "short", "modules")
	if err != nil {
		b.logger().Debug("could not list modules", "error", err)
		return "", "", "", false
	}
	scanner := bufio.NewScanner(bytes.NewReader(out))
	for scanner.Scan() {
		line := scanner.Text()
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		moduleName := fields[1]
		if moduleName != "module-null-sink" && moduleName != "module-pipe-sink" {
			continue
		}
		if strings.Contains(line, "sink_name="+sinkName) {
			parts := strings.SplitN(line, "\t", 3)
			args := line
			if len(parts) == 3 {
				args = parts[2]
			}
			return fields[0], moduleName, args, true
		}
	}
	return "", "", "", false
}

func (b PulseBackend) unloadModule(ctx context.Context, moduleID string) error {
	_, err := b.runOutput(ctx, "pactl", "unload-module", moduleID)
	return err
}

func (b PulseBackend) moveExistingSinkInputs(ctx context.Context, sinkName string) error {
	out, err := b.runOutput(ctx, "pactl", "list", "short", "sink-inputs")
	if err != nil {
		return err
	}
	scanner := bufio.NewScanner(bytes.NewReader(out))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 0 {
			continue
		}
		inputID := fields[0]
		if _, err := b.runOutput(ctx, "pactl", "move-sink-input", inputID, sinkName); err != nil {
			return err
		}
		b.logger().Debug("moved existing sink input", "input", inputID, "sink", sinkName)
	}
	return scanner.Err()
}

func (b PulseBackend) runOutput(ctx context.Context, name string, args ...string) ([]byte, error) {
	b.logger().Debug("running command", "command", name, "args", args)
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			return nil, fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
		}
		return nil, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, msg)
	}
	return out, nil
}

func (b PulseBackend) logger() *slog.Logger {
	if b.Log != nil {
		return b.Log
	}
	return slog.Default()
}
