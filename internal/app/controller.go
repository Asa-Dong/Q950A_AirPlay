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
			SinkLatency:          cfg.SinkLatency + cfg.RenderDelay,
			DefaultVolumePercent: cfg.VolumePercent,
			Log:                  logger,
		},
		log: logger,
		status: Status{
			State:        StateDisconnected,
			Sink:         cfg.SinkName,
			VolumePct:    cfg.VolumePercent,
			MaxVolumePct: cfg.MaxVolumePercent,
			VolumeDB:     VolumePercentToDB(calcEffectiveVolume(cfg.VolumePercent, cfg.MaxVolumePercent)),
			LatencyMS:    durationMillis(cfg.RenderDelay),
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
	c.status = Status{State: StateConnecting, Sink: cfg.SinkName, VolumePct: cfg.VolumePercent, MaxVolumePct: cfg.MaxVolumePercent, VolumeDB: VolumePercentToDB(calcEffectiveVolume(cfg.VolumePercent, cfg.MaxVolumePercent)), LatencyMS: durationMillis(cfg.RenderDelay)}
	runCtx, cancel := context.WithCancel(ctx)
	c.cancel = cancel
	c.mu.Unlock()

	totalLatency := cfg.SinkLatency + cfg.RenderDelay
	c.log.Info("ensuring virtual output", "sink", cfg.SinkName, "description", cfg.SinkDescription, "sink_latency", cfg.SinkLatency, "render_delay", cfg.RenderDelay, "total_latency", totalLatency)
	c.audio.SinkName = cfg.SinkName
	c.audio.SinkDescription = cfg.SinkDescription
	c.audio.SinkLatency = totalLatency
	c.audio.DefaultVolumePercent = cfg.VolumePercent
	previousDefaultSink := ""
	c.mu.Lock()
	targetVolume := c.status.VolumePct
	c.mu.Unlock()
	if targetVolume <= 0 {
		targetVolume = cfg.VolumePercent
	}
	if targetVolume <= 0 {
		targetVolume = DefaultVolumePercent
	}
	if cfg.AutoDefault {
		var err error
		previousDefaultSink, err = c.audio.PhysicalDefaultSink(ctx)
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
	cleanupSink := func() {
		if err := c.audio.UnloadSink(ctx, sink); err != nil {
			c.log.Warn("could not clean up virtual output after failed start", "sink", sink.Name, "error", err)
		}
		c.mu.Lock()
		if c.sink.ModuleID == sink.ModuleID {
			c.sink = audio.Sink{}
		}
		c.mu.Unlock()
	}
	// module-pipe-sink may retain or report a 100% volume while being created.
	// Apply the chosen volume before making it the default output.
	c.setInitialSinkVolume(ctx, sink.Name, targetVolume)
	volumePercent := targetVolume
	effectivePercent := calcEffectiveVolume(volumePercent, cfg.MaxVolumePercent)
	volumeDB := VolumePercentToDB(effectivePercent)

	device, err := airplay.Resolve(ctx, airplay.DiscoveryOptions{
		Host:    cfg.Host,
		Port:    cfg.Port,
		Name:    cfg.TargetName,
		Timeout: cfg.DiscoveryTime,
		Mode:    cfg.DiscoveryMode,
	})
	if err != nil {
		cancel()
		cleanupSink()
		c.setError(err)
		return err
	}
	c.log.Info("resolved AirPlay target", "name", device.Name, "host", device.Host, "port", device.Port)

	sender := airplay.Sender{
		Device: device,
		Options: airplay.SenderOptions{
			SampleRate:      DefaultSampleRate,
			Channels:        DefaultChannels,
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
		cleanupSink()
		c.setError(err)
		return err
	}

	capture, err := c.audio.StartMonitorCapture(runCtx, sink, audio.StreamConfig{
		SampleRate: DefaultSampleRate,
		Channels:   DefaultChannels,
	})
	if err != nil {
		session.Close()
		cancel()
		cleanupSink()
		c.setError(err)
		return err
	}

	// Play brief silence into the pipe sink to make it RUNNING.
	// module-pipe-sink ignores pactl set-sink-volume when SUSPENDED;
	// the activation stream keeps it RUNNING while we switch the default
	// so GNOME reads the correct volume instead of 100%.
	deactivate := c.audio.ActivateAndSetVolume(ctx, sink.Name, targetVolume)

	if cfg.AutoDefault {
		if err := c.activateDefaultOutput(ctx, sink.Name, previousDefaultSink); err != nil {
			deactivate()
			_ = capture.Close()
			session.Close()
			cancel()
			cleanupSink()
			c.setError(err)
			return err
		}
		// Re-apply after default switch in case WirePlumber overrode it.
		c.setInitialSinkVolume(ctx, sink.Name, targetVolume)
	}

	// Stop activation stream; real app streams now keep the sink RUNNING.
	deactivate()
	go c.restoreInitialSinkVolume(runCtx, sink.Name, targetVolume)

	c.mu.Lock()
	c.sink = sink
	c.capture = capture
	c.session = session
	c.status = Status{State: StateStreaming, Target: device.Name, Sink: sink.Name, VolumePct: volumePercent, MaxVolumePct: cfg.MaxVolumePercent, VolumeDB: volumeDB, LatencyMS: durationMillis(cfg.RenderDelay)}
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
		c.log.Warn("AirPlay device scan failed", "error", err)
		return nil, err
	}
	c.log.Info("AirPlay device scan completed", "services", len(services))
	seen := make(map[string]bool)
	targets := make([]Target, 0, len(services))
	for _, svc := range services {
		cleanName := airplay.CleanDeviceName(svc.Instance)
		host := svc.Host
		if len(svc.Addrs) > 0 {
			host = svc.Addrs[0].String()
		}
		c.log.Info("AirPlay service discovered",
			"instance", svc.Instance,
			"name", cleanName,
			"service", svc.Service,
			"host", host,
			"port", svc.Port,
		)
		if cleanName == "" {
			continue
		}
		key := strings.ToLower(cleanName)
		if seen[key] {
			c.log.Info("AirPlay device omitted as duplicate", "name", cleanName)
			continue
		}
		seen[key] = true

		targets = append(targets, Target{
			Name:    cleanName,
			Service: svc.Service,
			Host:    host,
			Port:    svc.Port,
		})
	}
	c.log.Info("AirPlay device scan results", "targets", len(targets))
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

func (c *Controller) SetMaxVolumePercent(ctx context.Context, percent int) error {
	percent = clampPercent(percent)
	c.mu.Lock()
	c.cfg.MaxVolumePercent = percent
	c.status.MaxVolumePct = percent
	systemPercent := c.status.VolumePct
	session := c.session
	c.mu.Unlock()

	effectivePercent := calcEffectiveVolume(systemPercent, percent)
	db := VolumePercentToDB(effectivePercent)
	c.mu.Lock()
	c.status.VolumeDB = db
	c.mu.Unlock()

	if session != nil {
		if err := session.SetVolume(db); err != nil {
			return fmt.Errorf("app: set AirPlay receiver max volume limit: %w", err)
		}
		c.log.Info("set AirPlay receiver max volume limit", "max_percent", percent, "effective_percent", effectivePercent, "db", db)
	}
	return nil
}

func (c *Controller) SetVolumePercent(ctx context.Context, percent int) error {
	percent = clampPercent(percent)
	c.mu.Lock()
	c.cfg.VolumePercent = percent
	maxVolPct := c.cfg.MaxVolumePercent
	if maxVolPct < 0 {
		maxVolPct = DefaultMaxVolumePercent
	}
	effectivePercent := calcEffectiveVolume(percent, maxVolPct)
	db := VolumePercentToDB(effectivePercent)

	sinkName := c.sink.Name
	if sinkName == "" {
		sinkName = c.cfg.SinkName
	}
	session := c.session
	c.status.VolumePct = percent
	c.status.MaxVolumePct = maxVolPct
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
		c.log.Info("set AirPlay receiver volume", "percent", percent, "effective_percent", effectivePercent, "db", db)
	}
	return nil
}

func (c *Controller) trackSystemVolume(ctx context.Context, capture *audio.Capture, session *airplay.Session, sinkName string, lastPercent int) {
	if sinkName == "" {
		return
	}
	startupVolumeUntil := time.Now().Add(3 * time.Second)
	c.mu.Lock()
	maxVolPct := c.cfg.MaxVolumePercent
	if maxVolPct < 0 {
		maxVolPct = DefaultMaxVolumePercent
	}
	c.mu.Unlock()
	effectivePercent := calcEffectiveVolume(lastPercent, maxVolPct)
	db := VolumePercentToDB(effectivePercent)
	c.updateVolumeStatus(capture, session, lastPercent, maxVolPct, db)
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
		maxVolPct = c.cfg.MaxVolumePercent
		if maxVolPct < 0 {
			maxVolPct = DefaultMaxVolumePercent
		}
		c.mu.Unlock()
		if !current {
			return
		}
		percent, err := c.audio.SinkVolumePercent(ctx, sinkName)
		if err != nil {
			c.log.Debug("could not read system sink volume", "sink", sinkName, "error", err)
			continue
		}
		// WirePlumber may briefly report the synthetic 100% default while the
		// newly-created sink is being restored. Ignore that startup-only value;
		// after the grace period a real user change to 100% must be accepted.
		if percent == 100 && lastPercent != 100 && time.Now().Before(startupVolumeUntil) {
			continue
		}
		if percent == lastPercent {
			continue
		}
		lastPercent = percent
		effectivePercent = calcEffectiveVolume(percent, maxVolPct)
		db = VolumePercentToDB(effectivePercent)
		if session != nil {
			if err := session.SetVolume(db); err != nil {
				c.log.Warn("could not set AirPlay receiver volume", "volume_percent", percent, "effective_percent", effectivePercent, "volume_db", db, "error", err)
			} else {
				c.log.Info("updated AirPlay receiver volume", "percent", percent, "effective_percent", effectivePercent, "db", db)
			}
		}
		c.updateVolumeStatus(capture, session, percent, maxVolPct, db)
		c.log.Debug("tracked system volume", "percent", percent, "effective_percent", effectivePercent, "db", db)
	}
}

func (c *Controller) updateVolumeStatus(capture *audio.Capture, session *airplay.Session, percent int, maxPercent int, db float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.capture != capture || c.session != session {
		return
	}
	c.status.VolumePct = clampPercent(percent)
	c.status.MaxVolumePct = clampPercent(maxPercent)
	c.status.VolumeDB = db
	c.cfg.VolumePercent = c.status.VolumePct
	c.cfg.MaxVolumePercent = c.status.MaxVolumePct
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
		phys, err := c.audio.PhysicalDefaultSink(ctx)
		if err == nil && phys != "" && phys != appSink {
			restoreSink = phys
		} else {
			c.clearRestoreDefaultSink(restoreSink)
			return nil
		}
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

func (c *Controller) EnsurePhysicalDefault(ctx context.Context) error {
	c.mu.Lock()
	state := c.status.State
	c.mu.Unlock()
	if state == StateDisconnected {
		return c.restoreDefaultOutput(ctx)
	}
	return nil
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
	return audio.InitialVolumePercent(configured, observed)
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

func calcEffectiveVolume(systemPercent, maxPercent int) int {
	if maxPercent <= 0 {
		return 0
	}
	if maxPercent >= 100 {
		return clampPercent(systemPercent)
	}
	return clampPercent(int(math.Round(float64(systemPercent) * float64(maxPercent) / 100.0)))
}

func (c *Controller) setError(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cancel = nil
	c.status.State = StateError
	c.status.Error = err.Error()
}
