package control

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"

	"q950a-airplay-output/internal/app"
)

const (
	busName    = "org.q950a.AirPlayOutput"
	objectPath = "/org/q950a/AirPlayOutput"
	ifaceName  = "org.q950a.AirPlayOutput"
)

type Service struct {
	App *app.Controller
	Log *slog.Logger
}

type api struct {
	app *app.Controller
	log *slog.Logger
}

func (s Service) Run(ctx context.Context) error {
	if s.App == nil {
		return fmt.Errorf("control: app controller is required")
	}
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return err
	}
	defer conn.Close()

	reply, err := conn.RequestName(busName, dbus.NameFlagReplaceExisting)
	if err != nil {
		return err
	}
	if reply != dbus.RequestNameReplyPrimaryOwner {
		return fmt.Errorf("control: could not own DBus name %s", busName)
	}

	actions := api{app: s.App, log: s.Log}
	if err := conn.Export(actions, objectPath, ifaceName); err != nil {
		return err
	}
	conn.Export(introspect.NewIntrospectable(&introspect.Node{
		Name: objectPath,
		Interfaces: []introspect.Interface{
			{
				Name:    ifaceName,
				Methods: introspect.Methods(actions),
			},
		},
	}), objectPath, "org.freedesktop.DBus.Introspectable")

	<-ctx.Done()
	return nil
}

func (a api) Connect() (string, *dbus.Error) {
	if err := a.app.Start(context.Background()); err != nil {
		return "", dbus.MakeFailedError(err)
	}
	return a.Status()
}

func (a api) Disconnect() (string, *dbus.Error) {
	if err := a.app.Stop(context.Background()); err != nil {
		return "", dbus.MakeFailedError(err)
	}
	return a.Status()
}

func (a api) Scan() ([]string, *dbus.Error) {
	targets, err := a.app.ScanTargets(context.Background())
	if err != nil {
		return nil, dbus.MakeFailedError(err)
	}
	out := make([]string, 0, len(targets))
	for _, target := range targets {
		out = append(out, fmt.Sprintf("%s\t%s\t%s\t%d", target.Name, target.Service, target.Host, target.Port))
	}
	return out, nil
}

func (a api) SelectTarget(name string) (string, *dbus.Error) {
	if err := a.app.SelectTarget(context.Background(), strings.TrimSpace(name)); err != nil {
		return "", dbus.MakeFailedError(err)
	}
	return a.Status()
}

func (a api) SetRenderDelayMS(ms int32) (string, *dbus.Error) {
	if err := a.app.SetLatency(context.Background(), time.Duration(ms)*time.Millisecond); err != nil {
		return "", dbus.MakeFailedError(err)
	}
	return a.Status()
}

func (a api) SetVolumePercent(percent int32) (string, *dbus.Error) {
	if err := a.app.SetVolumePercent(context.Background(), int(percent)); err != nil {
		return "", dbus.MakeFailedError(err)
	}
	return a.Status()
}

func (a api) SetMaxVolumePercent(percent int32) (string, *dbus.Error) {
	if err := a.app.SetMaxVolumePercent(context.Background(), int(percent)); err != nil {
		return "", dbus.MakeFailedError(err)
	}
	return a.Status()
}

func (a api) Status() (string, *dbus.Error) {
	st := a.app.Status()
	return fmt.Sprintf("state=%s target=%s sink=%s volume_percent=%d max_volume_percent=%d volume_db=%.2f latency_ms=%d packets=%d frames=%d bytes=%d max_abs=%d last_max_abs=%d error=%s",
		st.State,
		st.Target,
		st.Sink,
		st.VolumePct,
		st.MaxVolumePct,
		st.VolumeDB,
		st.LatencyMS,
		st.Packets,
		st.Frames,
		st.Bytes,
		st.MaxAbs,
		st.LastMaxAbs,
		st.Error,
	), nil
}
