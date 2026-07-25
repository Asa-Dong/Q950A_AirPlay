package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"q950a-airplay-output/internal/airplay"
	"q950a-airplay-output/internal/app"
	"q950a-airplay-output/internal/audio"
	"q950a-airplay-output/internal/control"
)

func main() {
	command := "run"
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command = args[0]
		args = args[1:]
	}

	switch command {
	case "run", "start":
		if err := run(args); err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
	case "scan":
		if err := scan(args); err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
	case "ensure-sink":
		if err := ensureSink(args); err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
	case "help", "-h", "--help":
		usage(os.Stdout)
	default:
		usage(os.Stderr)
		os.Exit(2)
	}
}

func run(args []string) error {
	cfg, debug, err := parseConfig(args)
	if err != nil {
		return err
	}
	logger, closeLog, err := newLogger(cfg.LogFile, debug)
	if err != nil {
		return err
	}
	defer closeLog()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	controller := app.NewController(cfg, logger)
	if cfg.AutoConnect {
		if err := controller.Start(ctx); err != nil {
			_ = controller.Quit(context.Background())
			return err
		}
		logger.Info("streaming; press Ctrl-C to stop")
	} else {
		logger.Info("control service started; use GNOME extension or DBus to connect")
	}

	go func() {
		_ = runStatusLoop(ctx, controller, logger)
	}()
	go func() {
		if err := (control.Service{App: controller, Log: logger}).Run(ctx); err != nil && ctx.Err() == nil {
			logger.Error("DBus control service stopped", "error", err)
		}
	}()
	if cfg.AutoDefault {
		_ = controller.EnsurePhysicalDefault(ctx)
		go watchDefaultSink(ctx, controller, cfg, logger)
	}

	<-ctx.Done()
	return controller.Quit(context.Background())
}

func watchDefaultSink(ctx context.Context, controller *app.Controller, cfg app.Config, logger *slog.Logger) {
	ticker := time.NewTicker(750 * time.Millisecond)
	defer ticker.Stop()

	leftAppSink := false
	var leftAt time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		status := controller.Status()
		if status.State != app.StateStreaming {
			leftAppSink = false
			continue
		}

		defaultSink, err := controller.DefaultSink(ctx)
		if err != nil {
			logger.Debug("could not read default sink", "error", err)
			continue
		}
		if defaultSink != cfg.SinkName {
			if !leftAppSink {
				leftAt = time.Now()
				logger.Info("system output left AirPlay sink", "default_sink", defaultSink, "sink", cfg.SinkName)
			}
			leftAppSink = true
			continue
		}
		if !leftAppSink {
			continue
		}

		// Require the default to have been away for at least 3 seconds
		// to avoid restarting due to WirePlumber's brief default sink
		// transitions during connection setup.
		if time.Since(leftAt) < 3*time.Second {
			logger.Debug("default sink returned quickly, ignoring transient switch")
			leftAppSink = false
			continue
		}

		logger.Info("system output returned to AirPlay sink; restarting AirPlay session", "sink", cfg.SinkName)
		if err := controller.Restart(ctx); err != nil {
			logger.Error("failed to restart AirPlay session after output switch", "error", err)
		}
		leftAppSink = false
	}
}

func scan(args []string) error {
	fs := flag.NewFlagSet("scan", flag.ExitOnError)
	timeout := fs.Duration("timeout", 3*time.Second, "mDNS scan timeout")
	mode := fs.String("mdns-mode", "auto", "mDNS mode: auto, multicast, unicast")
	if err := fs.Parse(args); err != nil {
		return err
	}
	services, err := airplay.Scan(context.Background(), *timeout, *mode)
	if err != nil {
		return err
	}
	for _, svc := range services {
		fmt.Printf("= %s\n", svc.Instance)
		fmt.Printf("  service: %s\n", svc.Service)
		if svc.Host != "" {
			fmt.Printf("  host: %s\n", svc.Host)
		}
		for _, ip := range svc.Addrs {
			fmt.Printf("  address: %s\n", ip)
		}
		if svc.Port != 0 {
			fmt.Printf("  port: %d\n", svc.Port)
		}
		for _, item := range svc.Text {
			fmt.Printf("  txt: %s\n", item)
		}
	}
	return nil
}

func ensureSink(args []string) error {
	cfg, debug, err := parseConfig(args)
	if err != nil {
		return err
	}
	logger, closeLog, err := newLogger(cfg.LogFile, debug)
	if err != nil {
		return err
	}
	defer closeLog()
	backend := audio.PulseBackend{
		SinkName:             cfg.SinkName,
		SinkDescription:      cfg.SinkDescription,
		SinkLatency:          cfg.SinkLatency,
		DefaultVolumePercent: cfg.VolumePercent,
		Log:                  logger,
	}
	sink, err := backend.EnsureSink(context.Background())
	if err != nil {
		return err
	}
	if cfg.AutoDefault {
		if err := backend.SetDefaultSink(context.Background(), sink.Name); err != nil {
			return err
		}
	}
	fmt.Printf("sink=%s pipe=%s created=%t module=%s\n", sink.Name, sink.PipePath, sink.Created, sink.ModuleID)
	return nil
}

func parseConfig(args []string) (app.Config, bool, error) {
	cfg := app.DefaultConfig()
	fs := flag.NewFlagSet("q950a-airplay-output", flag.ExitOnError)
	fs.StringVar(&cfg.TargetName, "target-name", cfg.TargetName, "receiver name filter")
	fs.StringVar(&cfg.Host, "host", "", "receiver host or IP; skips mDNS when used with --port")
	fs.IntVar(&cfg.Port, "port", 0, "receiver RTSP port; skips mDNS when used with --host")
	fs.StringVar(&cfg.SinkName, "sink-name", cfg.SinkName, "Pulse/PipeWire sink name")
	fs.StringVar(&cfg.SinkDescription, "sink-description", cfg.SinkDescription, "system-visible output description")
	fs.BoolVar(&cfg.AutoDefault, "set-default", false, "set the virtual sink as the default output")
	fs.BoolVar(&cfg.AutoConnect, "auto-connect", cfg.AutoConnect, "connect to the AirPlay receiver immediately on startup")
	fs.IntVar(&cfg.VolumePercent, "volume", cfg.VolumePercent, "initial volume percentage (0-100)")
	fs.IntVar(&cfg.MaxVolumePercent, "max-volume", cfg.MaxVolumePercent, "maximum AirPlay receiver volume percentage (0-100)")
	fs.BoolVar(&cfg.AuthSetup, "auth-setup", cfg.AuthSetup, "send /auth-setup before transient pair setup")
	fs.DurationVar(&cfg.RenderDelay, "render-delay", cfg.RenderDelay, "AirPlay RTP render delay")
	fs.DurationVar(&cfg.SinkLatency, "sink-latency", cfg.SinkLatency, "system-visible virtual sink latency")
	fs.DurationVar(&cfg.DiscoveryTime, "discovery-timeout", cfg.DiscoveryTime, "mDNS discovery timeout")
	fs.StringVar(&cfg.DiscoveryMode, "mdns-mode", cfg.DiscoveryMode, "mDNS mode: auto, multicast, unicast")
	fs.StringVar(&cfg.LogFile, "log-file", defaultLogPath(), "log file path")
	debug := fs.Bool("debug", false, "enable debug logging")
	if err := fs.Parse(args); err != nil {
		return app.Config{}, false, err
	}
	if (cfg.Host == "") != (cfg.Port == 0) {
		return app.Config{}, false, fmt.Errorf("--host and --port must be provided together")
	}
	return cfg, *debug, nil
}

func newLogger(path string, debug bool) (*slog.Logger, func(), error) {
	level := slog.LevelInfo
	if debug {
		level = slog.LevelDebug
	}
	var writers []io.Writer
	writers = append(writers, os.Stderr)
	var file *os.File
	if path != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, nil, err
		}
		var err error
		file, err = os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return nil, nil, err
		}
		writers = append(writers, file)
	}
	handler := slog.NewTextHandler(io.MultiWriter(writers...), &slog.HandlerOptions{Level: level})
	closeFn := func() {
		if file != nil {
			_ = file.Close()
		}
	}
	return slog.New(handler), closeFn, nil
}

func defaultLogPath() string {
	if stateHome := os.Getenv("XDG_STATE_HOME"); stateHome != "" {
		return filepath.Join(stateHome, "q950a-airplay-output", "app.log")
	}
	if home := os.Getenv("HOME"); home != "" {
		return filepath.Join(home, ".local", "state", "q950a-airplay-output", "app.log")
	}
	return filepath.Join(os.TempDir(), "q950a-airplay-output.log")
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "Usage:")
	fmt.Fprintln(w, "  q950a-airplay-output run [flags]")
	fmt.Fprintln(w, "  q950a-airplay-output scan [--timeout 3s]")
	fmt.Fprintln(w, "  q950a-airplay-output ensure-sink [flags]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Common flags:")
	fmt.Fprintln(w, "  --target-name Samsung")
	fmt.Fprintln(w, "  --host 192.0.2.10 --port 7000")
	fmt.Fprintln(w, "  --set-default")
	fmt.Fprintln(w, "  --log-file "+strconv.Quote(defaultLogPath()))
}

func runStatusLoop(ctx context.Context, controller *app.Controller, logger *slog.Logger) error {
	if controller == nil {
		return fmt.Errorf("app controller is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			status := controller.Status()
			logger.Info("status",
				"state", status.State,
				"target", status.Target,
				"sink", status.Sink,
				"packets", status.Packets,
				"frames", status.Frames,
				"max_abs", status.MaxAbs,
				"last_max_abs", status.LastMaxAbs,
				"error", status.Error,
			)
		}
	}
}
