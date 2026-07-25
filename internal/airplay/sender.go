package airplay

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	ap2 "q950a-airplay-output/internal/airplay/protocol/airplay2"
	"q950a-airplay-output/internal/airplay/protocol/raop"
)

type SenderOptions struct {
	SampleRate      int
	Channels        int
	FramesPerPacket int
	VolumeDB        float64
	SetVolume       bool
	AuthSetup       bool
	RenderDelay     time.Duration
	TimingProtocol  string
	AppName         string
}

type Sender struct {
	Device  Device
	Options SenderOptions
	Log     *slog.Logger
}

type Session struct {
	session       *raop.Session
	eventsConn    net.Conn
	ptp           *ap2.PTPMaster
	controlConn   *net.UDPConn
	timingConn    *net.UDPConn
	rtpConn       *net.UDPConn
	history       *raop.PacketHistory
	controlStats  *raop.ControlStats
	timingStats   *raop.TimingStats
	stopIO        context.CancelFunc
	dataDest      *net.UDPAddr
	controlDest   *net.UDPAddr
	sessionHeader string
	cfg           ap2.AudioConfig
	log           *slog.Logger
	closeOnce     sync.Once
}

type StreamStats = ap2.StreamStats

func (s Sender) Setup(ctx context.Context) (*Session, error) {
	opts := s.Options.withDefaults()
	log := s.logger()
	device := s.Device
	if device.Host == "" || device.Port == 0 {
		return nil, fmt.Errorf("airplay: device host and port are required")
	}
	timingProtocol := strings.ToUpper(opts.TimingProtocol)
	if timingProtocol != "PTP" && timingProtocol != "NTP" {
		return nil, fmt.Errorf("airplay: unsupported timing protocol %q", opts.TimingProtocol)
	}

	localIP, err := localIPv4For(device.Host, device.Port)
	if err != nil {
		return nil, err
	}
	mac, ifaceName, err := localHardwareAddrForIP(localIP)
	if err != nil {
		return nil, err
	}
	deviceID := strings.ToUpper(mac.String())
	sessionUUID, err := randomUUID()
	if err != nil {
		return nil, err
	}
	groupUUID, err := randomUUID()
	if err != nil {
		return nil, err
	}
	clockID := clockIDFromMAC(mac)

	controlConn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return nil, err
	}
	rtpConn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		controlConn.Close()
		return nil, err
	}
	var timingConn *net.UDPConn
	if timingProtocol == "NTP" {
		timingConn, err = net.ListenUDP("udp4", nil)
		if err != nil {
			controlConn.Close()
			rtpConn.Close()
			return nil, err
		}
	}

	ioCtx, stopIO := context.WithCancel(context.Background())
	history := raop.NewPacketHistory()
	controlStats := &raop.ControlStats{}
	go func() {
		if err := raop.ServeControl(ioCtx, controlConn, history, controlStats); err != nil && ioCtx.Err() == nil {
			log.Warn("control responder stopped", "error", err)
		}
	}()
	timingStats := &raop.TimingStats{}
	if timingConn != nil {
		go func() {
			if err := raop.ServeTimingWithStats(ioCtx, timingConn, timingStats); err != nil && ioCtx.Err() == nil {
				log.Warn("timing responder stopped", "error", err)
			}
		}()
	}

	rtspSession, err := raop.Dial(device, raop.Config{
		SessionID:   sessionUUID,
		RequestHost: device.Host,
		Timeout:     5 * time.Second,
	})
	if err != nil {
		stopIO()
		controlConn.Close()
		if timingConn != nil {
			timingConn.Close()
		}
		rtpConn.Close()
		return nil, err
	}

	stream := &Session{
		session:      rtspSession,
		controlConn:  controlConn,
		timingConn:   timingConn,
		rtpConn:      rtpConn,
		history:      history,
		controlStats: controlStats,
		timingStats:  timingStats,
		stopIO:       stopIO,
		log:          log,
	}
	cleanupOnError := func(err error) (*Session, error) {
		stream.Close()
		return nil, err
	}

	log.Info("connecting AirPlay 2 receiver",
		"device", device.Name,
		"endpoint", net.JoinHostPort(device.Host, strconv.Itoa(device.Port)),
		"local_ip", localIP,
		"interface", ifaceName,
		"mac", deviceID,
		"session_uuid", sessionUUID,
		"timing", timingProtocol,
	)

	optionsResp, err := rtspSession.Options()
	if err != nil {
		return cleanupOnError(err)
	}
	if err := requireRTSP("OPTIONS", optionsResp); err != nil {
		return cleanupOnError(err)
	}
	log.Info("rtsp OPTIONS accepted", "status", optionsResp.StatusCode, "public", optionsResp.Headers.Get("Public"))

	if opts.AuthSetup {
		authResp, err := rtspSession.AuthSetup()
		if err != nil {
			return cleanupOnError(err)
		}
		if err := requireRTSP("AUTH-SETUP", authResp); err != nil {
			return cleanupOnError(err)
		}
		log.Info("AUTH-SETUP accepted", "status", authResp.StatusCode)
	} else {
		log.Info("AUTH-SETUP skipped")
	}

	if err := runPairVerifyPreflight(rtspSession); err != nil {
		log.Warn("PAIR-VERIFY preflight skipped", "error", err)
	}
	if err := runTransientPairSetup(rtspSession, deviceID); err != nil {
		return cleanupOnError(err)
	}
	log.Info("transient PAIR-SETUP complete; encrypted RTSP enabled")

	infoResp, err := rtspSession.InfoWithQualifier("txtAirPlay")
	if err != nil {
		return cleanupOnError(err)
	}
	if err := requireRTSP("GET /info", infoResp); err != nil {
		return cleanupOnError(err)
	}
	log.Info("encrypted GET /info accepted", "status", infoResp.StatusCode, "body_bytes", len(infoResp.Body))

	phase1Body, err := buildSetupPhase1(setupPhase1Options{
		TimingProtocol: timingProtocol,
		LocalIP:        localIP,
		LocalMAC:       mac,
		DeviceID:       deviceID,
		SessionUUID:    sessionUUID,
		GroupUUID:      groupUUID,
		TimingPort:     localUDPPort(timingConn),
		Name:           opts.AppName,
		LocalAddresses: localTimingAddresses(ifaceName, localIP),
	})
	if err != nil {
		return cleanupOnError(err)
	}
	setup1Resp, err := rtspSession.SetupBinaryPlist(phase1Body, "")
	if err != nil {
		return cleanupOnError(err)
	}
	if err := requireRTSP("SETUP session", setup1Resp); err != nil {
		return cleanupOnError(err)
	}
	phase1, err := parsePhase1Response(setup1Resp.Body)
	if err != nil {
		return cleanupOnError(err)
	}
	log.Info("SETUP session accepted",
		"event_port", phase1.EventPort,
		"timing_port", phase1.TimingPort,
		"timing_peers", strings.Join(phase1.TimingPeerAddresses, ","),
	)

	if timingProtocol == "PTP" {
		ptpPeers, err := ptpPeerIPs(device.Host)
		if err != nil {
			return cleanupOnError(err)
		}
		ptp, err := ap2.StartPTPMaster(ioCtx, ptpPeers, clockID)
		if err != nil {
			return cleanupOnError(fmt.Errorf("%w; grant the binary CAP_NET_BIND_SERVICE to bind UDP 319/320", err))
		}
		stream.ptp = ptp
		log.Info("PTP master started", "event_port", ap2.PTPEventPort, "general_port", ap2.PTPGeneralPort, "clock_id", fmt.Sprintf("%016x", clockID), "peers", joinIPs(ptpPeers))
	}

	if phase1.EventPort != 0 {
		eventsAddr := net.JoinHostPort(device.Host, strconv.Itoa(phase1.EventPort))
		eventsConn, err := net.DialTimeout("tcp", eventsAddr, 2*time.Second)
		if err != nil {
			log.Warn("events TCP connection failed", "address", eventsAddr, "error", err)
		} else {
			stream.eventsConn = eventsConn
			log.Info("events TCP connected", "address", eventsAddr)
		}
	}

	sessionHeader := setup1Resp.Headers.Get("Session")
	recordResp, err := rtspSession.Record(0, 0, sessionHeader)
	if err != nil {
		return cleanupOnError(err)
	}
	if err := requireRTSP("RECORD", recordResp); err != nil {
		return cleanupOnError(err)
	}
	log.Info("RECORD accepted", "status", recordResp.StatusCode)

	setPeersResp, err := rtspSession.SetPeers([]string{device.Host, localIP}, sessionHeader)
	if err != nil {
		return cleanupOnError(err)
	}
	if err := requireRTSP("SETPEERS", setPeersResp); err != nil {
		return cleanupOnError(err)
	}
	log.Info("SETPEERS accepted", "status", setPeersResp.StatusCode)

	shk, err := randomBytes(32)
	if err != nil {
		return cleanupOnError(err)
	}
	streamConnectionID := raop.RandomSSRC()
	phase2Body, err := buildSetupPhase2(setupPhase2Options{
		ControlPort:        controlConn.LocalAddr().(*net.UDPAddr).Port,
		SampleRate:         opts.SampleRate,
		FramesPerPacket:    opts.FramesPerPacket,
		StreamConnectionID: streamConnectionID,
		SHK:                shk,
		Codec:              "alac",
	})
	if err != nil {
		return cleanupOnError(err)
	}
	setup2Resp, err := rtspSession.SetupBinaryPlist(phase2Body, sessionHeader)
	if err != nil {
		return cleanupOnError(err)
	}
	if err := requireRTSP("SETUP stream", setup2Resp); err != nil {
		return cleanupOnError(err)
	}
	phase2, err := parsePhase2Response(setup2Resp.Body)
	if err != nil {
		return cleanupOnError(err)
	}
	log.Info("SETUP stream accepted", "type", phase2.StreamType, "data_port", phase2.DataPort, "control_port", phase2.ControlPort, "stream_id", phase2.StreamID)

	stream.sessionHeader = sessionHeader
	stream.dataDest, err = net.ResolveUDPAddr("udp4", net.JoinHostPort(device.Host, strconv.Itoa(phase2.DataPort)))
	if err != nil {
		return cleanupOnError(err)
	}
	stream.controlDest, err = net.ResolveUDPAddr("udp4", net.JoinHostPort(device.Host, strconv.Itoa(phase2.ControlPort)))
	if err != nil {
		return cleanupOnError(err)
	}

	cfg := ap2.DefaultAudioConfig()
	cfg.SampleRate = opts.SampleRate
	cfg.Channels = opts.Channels
	cfg.FramesPerPacket = opts.FramesPerPacket
	cfg.PayloadType = uint8(phase2.StreamType)
	if cfg.PayloadType == 0 {
		cfg.PayloadType = 96
	}
	cfg.InitialSeq = uint16(raop.RandomSSRC())
	cfg.InitialTimestamp = raop.RandomSSRC()
	cfg.SSRC = 0
	cfg.SHK = shk
	cfg.PTPClockID = clockID
	cfg.TimingProtocol = timingProtocol
	cfg.RenderDelay = opts.RenderDelay
	cfg.FirstPacketMarker = false
	stream.cfg = cfg

	flushResp, err := rtspSession.Flush(cfg.InitialSeq, cfg.InitialTimestamp, sessionHeader)
	if err != nil {
		return cleanupOnError(err)
	}
	if err := requireRTSP("FLUSH", flushResp); err != nil {
		return cleanupOnError(err)
	}
	log.Info("FLUSH accepted", "status", flushResp.StatusCode, "seq", cfg.InitialSeq, "rtptime", cfg.InitialTimestamp)

	if opts.SetVolume {
		volumeResp, err := rtspSession.SetVolume(opts.VolumeDB, sessionHeader)
		if err != nil {
			return cleanupOnError(err)
		}
		if err := requireRTSP("SET_PARAMETER volume", volumeResp); err != nil {
			return cleanupOnError(err)
		}
		log.Info("volume set", "db", opts.VolumeDB, "status", volumeResp.StatusCode)
	}

	_ = ctx
	return stream, nil
}

func (s *Session) Stream(ctx context.Context, r io.Reader) (StreamStats, error) {
	return s.StreamWithProgress(ctx, r, nil)
}

func (s *Session) StreamWithProgress(ctx context.Context, r io.Reader, progress func(StreamStats)) (StreamStats, error) {
	if s == nil {
		return StreamStats{}, fmt.Errorf("airplay: session is nil")
	}
	s.log.Info("starting encrypted ALAC RTP", "destination", s.dataDest.String(), "sample_rate", s.cfg.SampleRate, "channels", s.cfg.Channels, "frames_per_packet", s.cfg.FramesPerPacket, "render_delay", s.cfg.RenderDelay)
	cfg := s.cfg
	cfg.Progress = progress
	stats, err := ap2.StreamALACS16LEReader(ctx, s.rtpConn, s.dataDest, s.controlConn, s.controlDest, r, cfg, s.history)
	if err == nil {
		s.log.Info("stream stopped", "packets", stats.Packets, "frames", stats.Frames, "bytes", stats.Bytes, "sync_packets", stats.Sync.Packets)
	}
	if s.ptp != nil {
		ptp := s.ptp.Stats()
		s.log.Info("ptp stats",
			"sync_sent", ptp.SyncSent,
			"followup_sent", ptp.FollowUpSent,
			"announce_sent", ptp.AnnounceSent,
			"signaling_sent", ptp.SignalingSent,
			"delay_req", ptp.DelayReqReceived,
			"delay_resp", ptp.DelayRespSent,
			"announce_rx", ptp.AnnounceReceived,
		)
	}
	return stats, err
}

func (s *Session) SetVolume(db float64) error {
	if s == nil || s.session == nil {
		return fmt.Errorf("airplay: session is nil")
	}
	resp, err := s.session.SetVolume(db, s.sessionHeader)
	if err != nil {
		return err
	}
	if err := requireRTSP("SET_PARAMETER volume", resp); err != nil {
		return err
	}
	s.log.Info("volume set", "db", db, "status", resp.StatusCode)
	return nil
}

func (s *Session) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		if s.session != nil {
			_, _ = s.session.Teardown(s.sessionHeader)
		}
		if s.stopIO != nil {
			s.stopIO()
		}
		if s.eventsConn != nil {
			_ = s.eventsConn.Close()
		}
		if s.ptp != nil {
			s.ptp.Close()
		}
		if s.rtpConn != nil {
			_ = s.rtpConn.Close()
		}
		if s.controlConn != nil {
			_ = s.controlConn.Close()
		}
		if s.timingConn != nil {
			_ = s.timingConn.Close()
		}
		if s.session != nil {
			_ = s.session.Close()
		}
	})
}

func (s *Session) PTPSnapshot() ap2.PTPStatsSnapshot {
	if s == nil || s.ptp == nil {
		return ap2.PTPStatsSnapshot{}
	}
	return s.ptp.Stats()
}

func (s Sender) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func (o SenderOptions) withDefaults() SenderOptions {
	if o.SampleRate == 0 {
		o.SampleRate = 44100
	}
	if o.Channels == 0 {
		o.Channels = 2
	}
	if o.FramesPerPacket == 0 {
		o.FramesPerPacket = 352
	}
	if o.RenderDelay == 0 {
		o.RenderDelay = 2 * time.Second
	}
	if o.TimingProtocol == "" {
		o.TimingProtocol = "PTP"
	}
	if o.AppName == "" {
		o.AppName = "q950a-airplay-output"
	}
	return o
}
