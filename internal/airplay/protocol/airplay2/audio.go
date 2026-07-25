package airplay2

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"time"

	"golang.org/x/crypto/chacha20poly1305"

	"q950a-airplay-output/internal/airplay/protocol/raop"
)

type AudioConfig struct {
	SampleRate        int
	Channels          int
	FramesPerPacket   int
	PayloadType       uint8
	InitialSeq        uint16
	InitialTimestamp  uint32
	SSRC              uint32
	SHK               []byte
	PTPClockID        uint64
	TimingProtocol    string
	RenderDelay       time.Duration
	FirstPacketMarker bool
	Progress          func(StreamStats)
}

type SyncStats struct {
	Packets uint64
}

type StreamStats struct {
	raop.PCMStreamStats
	Sync SyncStats
}

func DefaultAudioConfig() AudioConfig {
	return AudioConfig{
		SampleRate:        44100,
		Channels:          2,
		FramesPerPacket:   352,
		PayloadType:       96,
		InitialSeq:        0,
		InitialTimestamp:  0,
		SSRC:              raop.RandomSSRC(),
		RenderDelay:       2 * time.Second,
		FirstPacketMarker: true,
	}
}

func (c AudioConfig) Validate() error {
	if c.SampleRate <= 0 {
		return errors.New("airplay2: sample rate must be positive")
	}
	if c.Channels <= 0 {
		return errors.New("airplay2: channels must be positive")
	}
	if c.FramesPerPacket <= 0 {
		return errors.New("airplay2: frames per packet must be positive")
	}
	if c.PayloadType > 127 {
		return errors.New("airplay2: payload type must fit in 7 bits")
	}
	if len(c.SHK) != chacha20poly1305.KeySize {
		return fmt.Errorf("airplay2: SHK must be %d bytes", chacha20poly1305.KeySize)
	}
	return nil
}

func (c AudioConfig) PacketPayloadBytes() int {
	return c.FramesPerPacket * c.Channels * 2
}

func StreamALACS16LEReader(ctx context.Context, conn *net.UDPConn, dest *net.UDPAddr, controlConn *net.UDPConn, controlDest *net.UDPAddr, r io.Reader, cfg AudioConfig, history *raop.PacketHistory) (StreamStats, error) {
	if err := cfg.Validate(); err != nil {
		return StreamStats{}, err
	}
	if conn == nil {
		return StreamStats{}, errors.New("airplay2: RTP UDP connection is nil")
	}
	if dest == nil {
		return StreamStats{}, errors.New("airplay2: RTP destination is nil")
	}
	if r == nil {
		return StreamStats{}, errors.New("airplay2: PCM reader is nil")
	}

	aead, err := chacha20poly1305.New(cfg.SHK)
	if err != nil {
		return StreamStats{}, err
	}
	encoder, err := raop.NewALACEscapeEncoder(cfg.SampleRate, cfg.Channels, cfg.FramesPerPacket)
	if err != nil {
		return StreamStats{}, err
	}

	src := make([]byte, cfg.PacketPayloadBytes())
	alacBuf := make([]byte, cfg.PacketPayloadBytes()+16)
	wireBuf := make([]byte, 12+cfg.PacketPayloadBytes()+16+chacha20poly1305.Overhead+8)
	nonce12Buf := make([]byte, chacha20poly1305.NonceSize)
	aadBuf := make([]byte, 8)

	seq := cfg.InitialSeq
	timestamp := cfg.InitialTimestamp
	first := true
	lastSyncRTP := uint32(0)
	syncSeq := uint16(0)
	firstSync := true
	stats := StreamStats{}
	pacer := newPacketPacer(cfg)
	for {
		if err := ctx.Err(); err != nil {
			return stats, nil
		}
		_, err := io.ReadFull(r, src)
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return stats, nil
			}
			return stats, err
		}

		packetMax := maxAbsS16LE(src)
		stats.LastMaxAbs = packetMax
		stats.MaxAbs = max(stats.MaxAbs, packetMax)
		payload, err := encoder.EncodeS16LEInto(src, alacBuf)
		if err != nil {
			return stats, err
		}

		if maybeSendAudioSync(controlConn, controlDest, cfg, syncSeq, timestamp, firstSync, &lastSyncRTP) {
			stats.Sync.Packets++
			syncSeq++
			firstSync = false
		}

		wire, err := buildEncryptedRTPPacketInto(wireBuf, aead, seq, timestamp, cfg.SSRC, cfg.PayloadType, payload, first && cfg.FirstPacketMarker, nonce12Buf, aadBuf)
		if err != nil {
			return stats, err
		}
		n, err := conn.WriteToUDP(wire, dest)
		if err != nil {
			return stats, err
		}
		if n != len(wire) {
			return stats, fmt.Errorf("airplay2: short RTP write: %d of %d bytes", n, len(wire))
		}
		history.Store(wire)
		stats.Packets++
		stats.Frames += uint64(cfg.FramesPerPacket)
		stats.Bytes += uint64(len(payload))
		reportProgress(cfg, stats)
		if !pacer.Wait(ctx) {
			return stats, nil
		}
		seq++
		timestamp += uint32(cfg.FramesPerPacket)
		first = false
	}
}

func StreamPCMS16Reader(ctx context.Context, conn *net.UDPConn, dest *net.UDPAddr, controlConn *net.UDPConn, controlDest *net.UDPAddr, r io.Reader, cfg AudioConfig, history *raop.PacketHistory, bigEndian bool) (StreamStats, error) {
	if err := cfg.Validate(); err != nil {
		return StreamStats{}, err
	}
	if conn == nil {
		return StreamStats{}, errors.New("airplay2: RTP UDP connection is nil")
	}
	if dest == nil {
		return StreamStats{}, errors.New("airplay2: RTP destination is nil")
	}
	if r == nil {
		return StreamStats{}, errors.New("airplay2: PCM reader is nil")
	}

	aead, err := chacha20poly1305.New(cfg.SHK)
	if err != nil {
		return StreamStats{}, err
	}

	src := make([]byte, cfg.PacketPayloadBytes())
	payload := make([]byte, cfg.PacketPayloadBytes())
	wireBuf := make([]byte, 12+cfg.PacketPayloadBytes()+chacha20poly1305.Overhead+8)
	nonce12Buf := make([]byte, chacha20poly1305.NonceSize)
	aadBuf := make([]byte, 8)

	seq := cfg.InitialSeq
	timestamp := cfg.InitialTimestamp
	first := true
	lastSyncRTP := uint32(0)
	syncSeq := uint16(0)
	firstSync := true
	stats := StreamStats{}
	pacer := newPacketPacer(cfg)
	for {
		if err := ctx.Err(); err != nil {
			return stats, nil
		}
		_, err := io.ReadFull(r, src)
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return stats, nil
			}
			return stats, err
		}
		packetMax := maxAbsS16LE(src)
		stats.LastMaxAbs = packetMax
		stats.MaxAbs = max(stats.MaxAbs, packetMax)
		if bigEndian {
			for i := 0; i+1 < len(src); i += 2 {
				payload[i], payload[i+1] = src[i+1], src[i]
			}
		} else {
			copy(payload, src)
		}

		if maybeSendAudioSync(controlConn, controlDest, cfg, syncSeq, timestamp, firstSync, &lastSyncRTP) {
			stats.Sync.Packets++
			syncSeq++
			firstSync = false
		}

		wire, err := buildEncryptedRTPPacketInto(wireBuf, aead, seq, timestamp, cfg.SSRC, cfg.PayloadType, payload, first && cfg.FirstPacketMarker, nonce12Buf, aadBuf)
		if err != nil {
			return stats, err
		}
		n, err := conn.WriteToUDP(wire, dest)
		if err != nil {
			return stats, err
		}
		if n != len(wire) {
			return stats, fmt.Errorf("airplay2: short RTP write: %d of %d bytes", n, len(wire))
		}
		history.Store(wire)
		stats.Packets++
		stats.Frames += uint64(cfg.FramesPerPacket)
		stats.Bytes += uint64(len(payload))
		reportProgress(cfg, stats)
		if !pacer.Wait(ctx) {
			return stats, nil
		}
		seq++
		timestamp += uint32(cfg.FramesPerPacket)
		first = false
	}
}

func StreamAACADTSReader(ctx context.Context, conn *net.UDPConn, dest *net.UDPAddr, controlConn *net.UDPConn, controlDest *net.UDPAddr, r io.Reader, cfg AudioConfig, history *raop.PacketHistory) (StreamStats, error) {
	if err := cfg.Validate(); err != nil {
		return StreamStats{}, err
	}
	cmd := exec.CommandContext(ctx, "ffmpeg",
		"-hide_banner", "-loglevel", "error",
		"-f", "s16le",
		"-ar", fmt.Sprintf("%d", cfg.SampleRate),
		"-ac", fmt.Sprintf("%d", cfg.Channels),
		"-i", "pipe:0",
		"-c:a", "aac",
		"-profile:a", "aac_low",
		"-b:a", "128k",
		"-f", "adts",
		"pipe:1",
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return StreamStats{}, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return StreamStats{}, err
	}
	if err := cmd.Start(); err != nil {
		return StreamStats{}, err
	}
	go func() {
		_, _ = io.Copy(stdin, r)
		_ = stdin.Close()
	}()
	stats, streamErr := streamADTSFrames(ctx, stdout, conn, dest, controlConn, controlDest, cfg, history)
	waitErr := cmd.Wait()
	if streamErr != nil {
		return stats, streamErr
	}
	if waitErr != nil && ctx.Err() == nil {
		return stats, waitErr
	}
	return stats, nil
}

func streamADTSFrames(ctx context.Context, r io.Reader, conn *net.UDPConn, dest *net.UDPAddr, controlConn *net.UDPConn, controlDest *net.UDPAddr, cfg AudioConfig, history *raop.PacketHistory) (StreamStats, error) {
	aead, err := chacha20poly1305.New(cfg.SHK)
	if err != nil {
		return StreamStats{}, err
	}
	seq := cfg.InitialSeq
	timestamp := cfg.InitialTimestamp
	first := true
	lastSyncRTP := uint32(0)
	syncSeq := uint16(0)
	firstSync := true
	stats := StreamStats{}
	pacer := newPacketPacer(cfg)
	nonce12Buf := make([]byte, chacha20poly1305.NonceSize)
	aadBuf := make([]byte, 8)
	wireBuf := make([]byte, 12+1024+chacha20poly1305.Overhead+8)
	for {
		if err := ctx.Err(); err != nil {
			return stats, nil
		}
		payload, err := readADTSFramePayload(r)
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return stats, nil
			}
			return stats, err
		}
		if maybeSendAudioSync(controlConn, controlDest, cfg, syncSeq, timestamp, firstSync, &lastSyncRTP) {
			stats.Sync.Packets++
			syncSeq++
			firstSync = false
		}
		wire, err := buildEncryptedRTPPacketInto(wireBuf, aead, seq, timestamp, cfg.SSRC, cfg.PayloadType, payload, first && cfg.FirstPacketMarker, nonce12Buf, aadBuf)
		if err != nil {
			return stats, err
		}
		n, err := conn.WriteToUDP(wire, dest)
		if err != nil {
			return stats, err
		}
		if n != len(wire) {
			return stats, fmt.Errorf("airplay2: short RTP write: %d of %d bytes", n, len(wire))
		}
		history.Store(wire)
		stats.Packets++
		stats.Frames += uint64(cfg.FramesPerPacket)
		stats.Bytes += uint64(len(payload))
		reportProgress(cfg, stats)
		if !pacer.Wait(ctx) {
			return stats, nil
		}
		seq++
		timestamp += uint32(cfg.FramesPerPacket)
		first = false
	}
}

func StreamEncodedPackets(ctx context.Context, conn *net.UDPConn, dest *net.UDPAddr, controlConn *net.UDPConn, controlDest *net.UDPAddr, packets []raop.EncodedPacket, cfg AudioConfig, history *raop.PacketHistory) (StreamStats, error) {
	if err := cfg.Validate(); err != nil {
		return StreamStats{}, err
	}
	if conn == nil {
		return StreamStats{}, errors.New("airplay2: RTP UDP connection is nil")
	}
	if dest == nil {
		return StreamStats{}, errors.New("airplay2: RTP destination is nil")
	}
	aead, err := chacha20poly1305.New(cfg.SHK)
	if err != nil {
		return StreamStats{}, err
	}

	seq := cfg.InitialSeq
	lastSyncRTP := uint32(0)
	syncSeq := uint16(0)
	firstSync := true
	stats := StreamStats{}
	start := time.Now()
	for _, packet := range packets {
		if err := ctx.Err(); err != nil {
			return stats, nil
		}
		if maybeSendAudioSync(controlConn, controlDest, cfg, syncSeq, packet.Timestamp, firstSync, &lastSyncRTP) {
			stats.Sync.Packets++
			syncSeq++
			firstSync = false
		}
		wire, err := buildEncryptedRTPPacket(aead, seq, packet.Timestamp, cfg.SSRC, cfg.PayloadType, packet.Data, packet.Marker && cfg.FirstPacketMarker)
		if err != nil {
			return stats, err
		}
		n, err := conn.WriteToUDP(wire, dest)
		if err != nil {
			return stats, err
		}
		if n != len(wire) {
			return stats, fmt.Errorf("airplay2: short RTP write: %d of %d bytes", n, len(wire))
		}
		history.Store(wire)
		stats.Packets++
		stats.Frames += uint64(packet.Frames)
		stats.Bytes += uint64(len(packet.Data))
		reportProgress(cfg, stats)
		seq++

		next := start.Add(time.Duration(int64(time.Second) * int64(stats.Frames) / int64(cfg.SampleRate)))
		if delay := time.Until(next); delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return stats, nil
			case <-timer.C:
			}
		}
	}
	return stats, nil
}

func reportProgress(cfg AudioConfig, stats StreamStats) {
	if cfg.Progress != nil {
		cfg.Progress(stats)
	}
}

type packetPacer struct {
	next   time.Time
	period time.Duration
	timer  *time.Timer
}

func newPacketPacer(cfg AudioConfig) *packetPacer {
	period := time.Duration(int64(time.Second) * int64(cfg.FramesPerPacket) / int64(cfg.SampleRate))
	return &packetPacer{
		next:   time.Now(),
		period: period,
	}
}

func (p *packetPacer) Wait(ctx context.Context) bool {
	if p == nil || p.period <= 0 {
		return ctx.Err() == nil
	}
	now := time.Now()
	if now.After(p.next.Add(4 * p.period)) {
		p.next = now
	}
	p.next = p.next.Add(p.period)
	delay := time.Until(p.next)
	if delay <= 0 {
		return ctx.Err() == nil
	}
	if p.timer == nil {
		p.timer = time.NewTimer(delay)
	} else {
		if !p.timer.Stop() {
			select {
			case <-p.timer.C:
			default:
			}
		}
		p.timer.Reset(delay)
	}
	select {
	case <-ctx.Done():
		return false
	case <-p.timer.C:
		return true
	}
}

func readADTSFramePayload(r io.Reader) ([]byte, error) {
	var header [7]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, err
	}
	if header[0] != 0xff || header[1]&0xf0 != 0xf0 {
		return nil, fmt.Errorf("airplay2: invalid ADTS sync %02x %02x", header[0], header[1])
	}
	frameLen := int(header[3]&0x03)<<11 | int(header[4])<<3 | int(header[5]&0xe0)>>5
	headerLen := 7
	if header[1]&0x01 == 0 {
		headerLen = 9
	}
	if frameLen < headerLen {
		return nil, fmt.Errorf("airplay2: invalid ADTS frame length %d", frameLen)
	}
	rest := make([]byte, frameLen-7)
	if _, err := io.ReadFull(r, rest); err != nil {
		return nil, err
	}
	if headerLen == 9 {
		return rest[2:], nil
	}
	return rest, nil
}

func maybeSendAudioSync(conn *net.UDPConn, dest *net.UDPAddr, cfg AudioConfig, seq uint16, rtpTimestamp uint32, first bool, lastSyncRTP *uint32) bool {
	if conn == nil || dest == nil {
		return false
	}
	if !first && rtpTimestamp-*lastSyncRTP < uint32(cfg.SampleRate) {
		return false
	}
	var packet []byte
	if cfg.TimingProtocol == "NTP" {
		sync := buildNTPSyncPacket(seq, rtpTimestamp, unixToNTP(time.Now().Add(cfg.RenderDelay)), first)
		packet = sync[:]
	} else {
		ptpNS := ptpClockNSAfter(cfg.RenderDelay)
		sync := buildPTPSyncPacket(seq, rtpTimestamp, ptpNS, rtpTimestamp+uint32(cfg.FramesPerPacket), cfg.PTPClockID, first)
		packet = sync[:]
	}
	if _, err := conn.WriteToUDP(packet, dest); err != nil {
		return false
	}
	*lastSyncRTP = rtpTimestamp
	return true
}

func buildEncryptedRTPPacketInto(wireBuf []byte, aead cipherAEAD, seq uint16, timestamp uint32, ssrc uint32, payloadType uint8, payload []byte, marker bool, nonce12Buf []byte, aadBuf []byte) ([]byte, error) {
	required := 12 + len(payload) + chacha20poly1305.Overhead + 8
	if len(wireBuf) < required {
		wireBuf = make([]byte, required)
	} else {
		wireBuf = wireBuf[:required]
	}

	wireBuf[0] = 0x80
	wireBuf[1] = payloadType & 0x7f
	if marker {
		wireBuf[1] |= 0x80
	}
	binary.BigEndian.PutUint16(wireBuf[2:4], seq)
	binary.BigEndian.PutUint32(wireBuf[4:8], timestamp)
	binary.BigEndian.PutUint32(wireBuf[8:12], ssrc)

	if len(nonce12Buf) < chacha20poly1305.NonceSize {
		nonce12Buf = make([]byte, chacha20poly1305.NonceSize)
	} else {
		clear(nonce12Buf[:chacha20poly1305.NonceSize])
	}
	binary.LittleEndian.PutUint16(nonce12Buf[4:6], seq)

	if len(aadBuf) < 8 {
		aadBuf = make([]byte, 8)
	}
	binary.BigEndian.PutUint32(aadBuf[0:4], timestamp)
	binary.BigEndian.PutUint32(aadBuf[4:8], ssrc)

	_ = aead.Seal(wireBuf[12:12], nonce12Buf[:chacha20poly1305.NonceSize], payload, aadBuf[:8])

	nonceStart := 12 + len(payload) + chacha20poly1305.Overhead
	copy(wireBuf[nonceStart:], nonce12Buf[4:12])

	return wireBuf, nil
}

func buildEncryptedRTPPacket(aead cipherAEAD, seq uint16, timestamp uint32, ssrc uint32, payloadType uint8, payload []byte, marker bool) ([]byte, error) {
	return buildEncryptedRTPPacketInto(nil, aead, seq, timestamp, ssrc, payloadType, payload, marker, nil, nil)
}

type cipherAEAD interface {
	Seal(dst, nonce, plaintext, additionalData []byte) []byte
}

func buildPTPSyncPacket(seq uint16, currentRTP uint32, ptpClockNS uint64, nextRTP uint32, clockID uint64, first bool) [28]byte {
	var packet [28]byte
	if first {
		packet[0] = 0x90
	} else {
		packet[0] = 0x80
	}
	packet[1] = 0xd7
	binary.BigEndian.PutUint16(packet[2:4], seq)
	binary.BigEndian.PutUint32(packet[4:8], currentRTP)
	secs := uint32(ptpClockNS / uint64(time.Second))
	nanos := ptpClockNS % uint64(time.Second)
	frac := uint32((nanos << 32) / uint64(time.Second))
	binary.BigEndian.PutUint32(packet[8:12], secs)
	binary.BigEndian.PutUint32(packet[12:16], frac)
	binary.BigEndian.PutUint32(packet[16:20], nextRTP)
	binary.BigEndian.PutUint64(packet[20:28], clockID)
	return packet
}

func buildNTPSyncPacket(seq uint16, rtpTimestamp uint32, ntpTimestamp uint64, first bool) [20]byte {
	var packet [20]byte
	if first {
		packet[0] = 0x90
	} else {
		packet[0] = 0x80
	}
	packet[1] = 0xd4
	binary.BigEndian.PutUint16(packet[2:4], seq)
	binary.BigEndian.PutUint32(packet[4:8], rtpTimestamp)
	binary.BigEndian.PutUint64(packet[8:16], ntpTimestamp)
	binary.BigEndian.PutUint32(packet[16:20], rtpTimestamp)
	return packet
}

func unixToNTP(t time.Time) uint64 {
	const ntpEpochOffset = 2208988800
	sec := uint64(t.Unix() + ntpEpochOffset)
	frac := (uint64(t.Nanosecond()) << 32) / uint64(time.Second)
	return sec<<32 | frac
}

func maxAbsS16LE(src []byte) uint16 {
	var maxValue uint16
	for i := 0; i+1 < len(src); i += 2 {
		sample := int16(binary.LittleEndian.Uint16(src[i : i+2]))
		var abs uint16
		if sample == -32768 {
			abs = 32768
		} else if sample < 0 {
			abs = uint16(-sample)
		} else {
			abs = uint16(sample)
		}
		if abs > maxValue {
			maxValue = abs
		}
	}
	return maxValue
}
