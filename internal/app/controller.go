package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

	"q950a-airplay-output/internal/airplay"
	"q950a-airplay-output/internal/audio"
)

type Target struct {
	Name    string
	Service string
	Host    string
	Port    int
}

type Controller struct {
	opMu               sync.Mutex
	cfg                Config
	audio              audio.PulseBackend
	log                *slog.Logger
	mu                 sync.Mutex
	status             Status
	sink               audio.Sink
	capture            *audio.Capture
	session            *airplay.Session
	cancel             context.CancelFunc
	restoreDefaultSink string
}

const resumeReconnectAfter = 15 * time.Second

const volumeStatusInterval = 750 * time.Millisecond

func NewController(cfg Config, logger *slog.Logger) *Controller {
	cfg = cfg.withDefaults()
	if logger == nil {
		logger = slog.Default()
	}
	return &Controller{
		cfg: cfg,
		audio: audio.PulseBackend{
			SinkName:             cfg.SinkName,
			SinkDescription:      cfg.SinkDescription,
			SinkLatency:          cfg.SinkLatency,
			DefaultVolumePercent: cfg.VolumePercent,
			Log:                  logger,
		},
		log: logger,
		status: Status{
			State:     StateDisconnected,
			Sink:      cfg.SinkName,
			VolumePct: cfg.VolumePercent,
			VolumeDB:  VolumePercentToDB(cfg.VolumePercent),
			LatencyMS: durationMillis(cfg.RenderDelay),
		},
	}
}

func (c *Controller) Start(ctx context.Context) error {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	return c.start(ctx)
}

func (c *Controller) start(ctx context.Context) error {
	c.mu.Lock()
	if c.cancel != nil {
		c.mu.Unlock()
		return nil
	}
	cfg := c.cfg
	c.status = Status{State: StateConnecting, Sink: cfg.SinkName, VolumePct: cfg.VolumePercent, VolumeDB: VolumePercentToDB(cfg.VolumePercent), LatencyMS: durationMillis(cfg.RenderDelay)}
	runCtx, cancel := context.WithCancel(context.Background())
	c.cancel = cancel
	c.mu.Unlock()

	c.log.Info("ensuring virtual output", "sink", cfg.SinkName, "description", cfg.SinkDescription, "latency", cfg.SinkLatency)
	c.audio.SinkName = cfg.SinkName
	c.audio.SinkDescription = cfg.SinkDescription
	c.audio.SinkLatency = cfg.SinkLatency
	c.audio.DefaultVolumePercent = cfg.VolumePercent
	previousDefaultSink := ""
	c.mu.Lock()
	targetVolume := c.status.VolumePct
	c.mu.Unlock()
	if targetVolume <= 0 {
		targetVolume = cfg.VolumePercent
	}
	if cfg.AutoDefault {
		var err error
		previousDefaultSink, err = c.audio.DefaultSink(ctx)
		if err != nil {
			cancel()
			c.setError(err)
			return err
		}
	}
	sink, err := c.audio.EnsureSink(ctx)
	if err != nil {
		cancel()
		c.setError(err)
		return err
	}
	c.mu.Lock()
	c.sink = sink
	c.mu.Unlock()
	// module-pipe-sink may retain or report a 100% volume while being created.
	// Apply the chosen volume before making it the default output.
	c.setInitialSinkVolume(ctx, sink.Name, targetVolume)
	if cfg.AutoDefault {
		if err := c.activateDefaultOutput(ctx, sink.Name, previousDefaultSink); err != nil {
			cancel()
			c.setError(err)
			return err
		}
		// Setting a default sink causes WirePlumber to restore device state
		// asynchronously. Reapply after the switch so a stored 100% value does
		// not replace the volume selected above.
		c.setInitialSinkVolume(ctx, sink.Name, targetVolume)
		go c.restoreInitialSinkVolume(runCtx, sink.Name, targetVolume)
	}
	volumePercent := targetVolume
	volumeDB := VolumePercentToDB(volumePercent)

	device, err := airplay.Resolve(ctx, airplay.DiscoveryOptions{
		Host:    cfg.Host,
		Port:    cfg.Port,
		Name:    cfg.TargetName,
		Timeout: cfg.DiscoveryTime,
		Mode:    cfg.DiscoveryMode,
	})
	if err != nil {
		cancel()
		if cfg.AutoDefault {
			_ = c.restoreDefaultOutput(ctx)
		}
		c.setError(err)
		return err
	}
	c.log.Info("resolved AirPlay target", "name", device.Name, "host", device.Host, "port", device.Port)

	sender := airplay.Sender{
		Device: device,
		Options: airplay.SenderOptions{
			SampleRate:      cfg.SampleRate,
			Channels:        cfg.Channels,
			FramesPerPacket: cfg.FramesPerPacket,
			VolumeDB:        volumeDB,
			SetVolume:       true,
			AuthSetup:       cfg.AuthSetup,
			RenderDelay:     cfg.RenderDelay,
			TimingProtocol:  "PTP",
			AppName:         "q950a-airplay-output",
		},
		Log: c.log,
	}
	session, err := sender.Setup(ctx)
	if err != nil {
		cancel()
		if cfg.AutoDefault {
			_ = c.restoreDefaultOutput(ctx)
		}
		c.setError(err)
		return err
	}

	capture, err := c.audio.StartMonitorCapture(runCtx, sink, audio.StreamConfig{
		SampleRate: cfg.SampleRate,
		Channels:   cfg.Channels,
	})
	if err != nil {
		session.Close()
		cancel()
		if cfg.AutoDefault {
			_ = c.restoreDefaultOutput(ctx)
		}
		c.setError(err)
		return err
	}

	c.mu.Lock()
	c.sink = sink
	c.capture = capture
	c.session = session
	c.status = Status{State: StateStreaming, Target: device.Name, Sink: sink.Name, VolumePct: volumePercent, VolumeDB: volumeDB, LatencyMS: durationMillis(cfg.RenderDelay)}
	c.mu.Unlock()

	go c.trackSystemVolume(runCtx, capture, session, sink.Name, volumePercent)
	go c.stream(runCtx, capture, session)
	return nil
}

func (c *Controller) Stop(ctx context.Context) error {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	return c.stop(ctx, true)
}

func (c *Controller) stop(ctx context.Context, restoreDefault bool) error {
	c.mu.Lock()
	cancel := c.cancel
	c.cancel = nil
	capture := c.capture
	c.capture = nil
	session := c.session
	c.session = nil
	shouldRestoreDefault := restoreDefault && c.cfg.AutoDefault
	c.status.State = StateDisconnected
	c.status.Error = ""
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if capture != nil {
		_ = capture.Close()
		_ = capture.Wait()
	}
	if session != nil {
		session.Close()
	}
	if shouldRestoreDefault {
		return c.restoreDefaultOutput(ctx)
	}
	return nil
}

func (c *Controller) Restart(ctx context.Context) error {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if err := c.stop(ctx, false); err != nil {
		return err
	}
	return c.start(ctx)
}

func (c *Controller) ScanTargets(ctx context.Context) ([]Target, error) {
	c.mu.Lock()
	cfg := c.cfg
	c.mu.Unlock()
	services, err := airplay.Scan(ctx, cfg.DiscoveryTime, cfg.DiscoveryMode)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	targets := make([]Target, 0, len(services))
	for _, svc := range services {
		if svc.Instance == "" {
			continue
		}
		cleanName := airplay.CleanDeviceName(svc.Instance)
		if cleanName == "" {
			continue
		}
		key := strings.ToLower(cleanName)
		if seen[key] {
			continue
		}
		seen[key] = true

		host := svc.Host
		if len(svc.Addrs) > 0 {
			host = svc.Addrs[0].String()
		}
		targets = append(targets, Target{
			Name:    cleanName,
			Service: svc.Service,
			Host:    host,
			Port:    svc.Port,
		})
	}
	return targets, nil
}

func (c *Controller) SelectTarget(ctx context.Context, name string) error {
	if name == "" {
		return fmt.Errorf("app: target name is required")
	}
	c.mu.Lock()
	wasRunning := c.cancel != nil
	c.cfg.TargetName = name
	c.status.Target = name
	c.mu.Unlock()
	if wasRunning {
		return c.Restart(ctx)
	}
	return nil
}

func (c *Controller) SetLatency(ctx context.Context, latency time.Duration) error {
	if latency < 0 {
		return fmt.Errorf("app: latency must not be negative")
	}
	c.mu.Lock()
	wasRunning := c.cancel != nil
	c.cfg.RenderDelay = latency
	c.status.LatencyMS = durationMillis(latency)
	c.mu.Unlock()
	if wasRunning {
		return c.Restart(ctx)
	}
	return nil
}

func (c *Controller) Quit(ctx context.Context) error {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if err := c.stop(ctx, true); err != nil {
		return err
	}
	if c.sink.Created {
		if err := c.audio.UnloadSink(ctx, c.sink); err != nil {
			return err
		}
		c.log.Info("unloaded app-owned virtual output", "module", c.sink.ModuleID, "sink", c.sink.Name)
	}
	return nil
}

func (c *Controller) DefaultSink(ctx context.Context) (string, error) {
	return c.audio.DefaultSink(ctx)
}

func (c *Controller) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}

func (c *Controller) SetVolumePercent(ctx context.Context, percent int) error {
	percent = clampPercent(percent)
	db := VolumePercentToDB(percent)
	c.mu.Lock()
	c.cfg.VolumePercent = percent
	sinkName := c.sink.Name
	if sinkName == "" {
		sinkName = c.cfg.SinkName
	}
	session := c.session
	c.status.VolumePct = percent
	c.status.VolumeDB = db
	c.mu.Unlock()

	if sinkName != "" {
		if err := c.audio.SetSinkVolumePercent(ctx, sinkName, percent); err != nil {
			c.log.Warn("could not set system sink volume", "sink", sinkName, "percent", percent, "error", err)
		}
	}
	if session != nil {
		if err := session.SetVolume(db); err != nil {
			return fmt.Errorf("app: set AirPlay receiver volume: %w", err)
		}
		c.log.Info("set AirPlay receiver volume", "percent", percent, "db", db)
	}
	return nil
}

func (c *Controller) trackSystemVolume(ctx context.Context, capture *audio.Capture, session *airplay.Session, sinkName string, lastPercent int) {
	if sinkName == "" {
		return
	}
	db := VolumePercentToDB(lastPercent)
	c.updateVolumeStatus(capture, session, lastPercent, db)
	ticker := time.NewTicker(volumeStatusInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		c.mu.Lock()
		current := c.capture == capture && c.session == session && c.status.State == StateStreaming
		c.mu.Unlock()
		if !current {
			return
		}
		percent, err := c.audio.SinkVolumePercent(ctx, sinkName)
		if err != nil {
			c.log.Debug("could not read system sink volume", "sink", sinkName, "error", err)
			continue
		}
		if percent == lastPercent {
			continue
		}
		lastPercent = percent
		db = VolumePercentToDB(percent)
		if session != nil {
			if err := session.SetVolume(db); err != nil {
				c.log.Warn("could not set AirPlay receiver volume", "volume_percent", percent, "volume_db", db, "error", err)
			} else {
				c.log.Info("updated AirPlay receiver volume", "volume_percent", percent, "volume_db", db)
			}
		}
		c.updateVolumeStatus(capture, session, percent, db)
		c.log.Debug("tracked system volume", "volume_percent", percent, "volume_db", db)
	}
}

func (c *Controller) updateVolumeStatus(capture *audio.Capture, session *airplay.Session, percent int, db float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.capture != capture || c.session != session {
		return
	}
	c.status.VolumePct = clampPercent(percent)
	c.status.VolumeDB = db
	c.cfg.VolumePercent = c.status.VolumePct
}

func (c *Controller) setInitialSinkVolume(ctx context.Context, sinkName string, percent int) {
	if err := c.audio.SetSinkVolumePercent(ctx, sinkName, percent); err != nil {
		c.log.Warn("could not set initial system sink volume", "sink", sinkName, "volume_percent", percent, "error", err)
	}
}

func (c *Controller) restoreInitialSinkVolume(ctx context.Context, sinkName string, percent int) {
	delays := []time.Duration{100 * time.Millisecond, 300 * time.Millisecond, 750 * time.Millisecond, 1500 * time.Millisecond}
	for _, delay := range delays {
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			c.setInitialSinkVolume(ctx, sinkName, percent)
		}
	}
}

func (c *Controller) stream(ctx context.Context, capture *audio.Capture, session *airplay.Session) {
	monitor := newResumeMonitor(resumeReconnectAfter)
	var restartOnce sync.Once
	var lastStatusUpdate time.Time

	stats, err := session.StreamWithProgress(ctx, capture.Reader, func(stats airplay.StreamStats) {
		now := time.Now()
		if now.Sub(lastStatusUpdate) >= time.Second {
			c.updateStreamStatus(capture, session, stats)
			lastStatusUpdate = now
		}
		if idleFor, ok := monitor.Observe(stats.LastMaxAbs, now); ok {
			restartOnce.Do(func() {
				c.log.Info("audio resumed after idle silence; restarting AirPlay session", "idle_for", idleFor)
				go c.restartCurrent(capture, session)
			})
		}
	})
	_ = capture.Close()
	_ = capture.Wait()
	session.Close()

	c.mu.Lock()
	defer c.mu.Unlock()
	owned := c.capture == capture || c.session == session
	if !owned {
		return
	}
	if c.capture == capture {
		c.capture = nil
	}
	if c.session == session {
		c.session = nil
	}
	if c.cancel != nil {
		c.cancel()
		c.cancel = nil
	}
	c.status.Packets = stats.Packets
	c.status.Frames = stats.Frames
	c.status.Bytes = stats.Bytes
	c.status.MaxAbs = stats.MaxAbs
	c.status.LastMaxAbs = stats.LastMaxAbs
	if errors.Is(ctx.Err(), context.Canceled) {
		c.status.State = StateDisconnected
		return
	}
	if err != nil {
		c.status.State = StateError
		c.status.Error = err.Error()
		c.log.Error("stream failed", "error", err)
		if c.cfg.AutoDefault {
			go c.restoreDefaultOutput(context.Background())
		}
		return
	}
	c.status.State = StateDisconnected
	if c.cfg.AutoDefault {
		go c.restoreDefaultOutput(context.Background())
	}
}

func (c *Controller) activateDefaultOutput(ctx context.Context, sinkName string, previousSink string) error {
	if sinkName == "" {
		return fmt.Errorf("app: sink is not configured")
	}
	current, err := c.audio.DefaultSink(ctx)
	if err != nil {
		return err
	}
	if previousSink == sinkName {
		previousSink = ""
	}
	if current == sinkName {
		c.rememberRestoreDefaultSink(previousSink)
		c.log.Info("system output already uses AirPlay sink", "sink", sinkName, "previous_sink", previousSink)
		return nil
	}
	if err := c.audio.SetDefaultSink(ctx, sinkName); err != nil {
		return err
	}
	if previousSink == "" {
		previousSink = current
	}
	c.rememberRestoreDefaultSink(previousSink)
	c.log.Info("set default system output", "sink", sinkName, "previous_sink", previousSink)
	return nil
}

func (c *Controller) rememberRestoreDefaultSink(sinkName string) {
	if sinkName == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.restoreDefaultSink == "" {
		c.restoreDefaultSink = sinkName
	}
}

func (c *Controller) restoreDefaultOutput(ctx context.Context) error {
	c.mu.Lock()
	restoreSink := c.restoreDefaultSink
	appSink := c.cfg.SinkName
	if c.sink.Name != "" {
		appSink = c.sink.Name
	}
	c.mu.Unlock()

	if restoreSink == "" || restoreSink == appSink {
		c.clearRestoreDefaultSink(restoreSink)
		return nil
	}
	current, err := c.audio.DefaultSink(ctx)
	if err != nil {
		return err
	}
	if current != appSink {
		c.log.Info("leaving current default system output unchanged", "current_sink", current, "restore_sink", restoreSink)
		c.clearRestoreDefaultSink(restoreSink)
		return nil
	}
	if err := c.audio.SetDefaultSink(ctx, restoreSink); err != nil {
		return err
	}
	c.clearRestoreDefaultSink(restoreSink)
	c.log.Info("restored default system output", "sink", restoreSink)
	return nil
}

func (c *Controller) clearRestoreDefaultSink(sinkName string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if sinkName == "" || c.restoreDefaultSink == sinkName {
		c.restoreDefaultSink = ""
	}
}

func (c *Controller) updateStreamStatus(capture *audio.Capture, session *airplay.Session, stats airplay.StreamStats) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.capture != capture || c.session != session {
		return
	}
	c.status.Packets = stats.Packets
	c.status.Frames = stats.Frames
	c.status.Bytes = stats.Bytes
	c.status.MaxAbs = stats.MaxAbs
	c.status.LastMaxAbs = stats.LastMaxAbs
}

func (c *Controller) restartCurrent(capture *audio.Capture, session *airplay.Session) {
	c.mu.Lock()
	current := c.capture == capture && c.session == session && c.cancel != nil && c.status.State == StateStreaming
	c.mu.Unlock()
	if !current {
		return
	}
	if err := c.Restart(context.Background()); err != nil {
		c.log.Error("failed to restart AirPlay session after idle resume", "error", err)
		c.setError(err)
	}
}

type resumeMonitor struct {
	idleAfter   time.Duration
	seenAudio   bool
	silenceFrom time.Time
}

func newResumeMonitor(idleAfter time.Duration) *resumeMonitor {
	return &resumeMonitor{idleAfter: idleAfter}
}

func (m *resumeMonitor) Observe(lastMaxAbs uint16, now time.Time) (time.Duration, bool) {
	if m == nil || m.idleAfter <= 0 {
		return 0, false
	}
	if lastMaxAbs != 0 {
		if m.seenAudio && !m.silenceFrom.IsZero() {
			idleFor := now.Sub(m.silenceFrom)
			if idleFor >= m.idleAfter {
				m.silenceFrom = time.Time{}
				return idleFor, true
			}
		}
		m.seenAudio = true
		m.silenceFrom = time.Time{}
		return 0, false
	}
	if m.seenAudio && m.silenceFrom.IsZero() {
		m.silenceFrom = now
	}
	return 0, false
}

func VolumePercentToDB(percent int) float64 {
	percent = clampPercent(percent)
	if percent <= 0 {
		return -144.0
	}
	if percent >= 100 {
		return 0.0
	}
	v := float64(percent) / 100.0
	return -30.0 * (1.0 - math.Cbrt(v))
}

func VolumeDBToPercent(db float64) int {
	if db <= -30.0 {
		return 0
	}
	if db >= 0.0 {
		return 100
	}
	v := 1.0 + db/30.0
	if v <= 0 {
		return 0
	}
	return clampPercent(int(math.Round(100.0 * v * v * v)))
}

// initialVolumePercent avoids treating PipeWire's synthetic 100% reading for
// module-pipe-sink as the user's requested volume. A real 100% choice is kept.
func initialVolumePercent(configured, observed int) int {
	configured = clampPercent(configured)
	observed = clampPercent(observed)
	if observed == 100 && configured != 100 {
		return configured
	}
	return observed
}

func durationMillis(d time.Duration) int {
	return int(d.Round(time.Millisecond) / time.Millisecond)
}

func clampPercent(percent int) int {
	if percent < 0 {
		return 0
	}
	if percent > 100 {
		return 100
	}
	return percent
}

func (c *Controller) setError(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cancel = nil
	c.status.State = StateError
	c.status.Error = err.Error()
}
