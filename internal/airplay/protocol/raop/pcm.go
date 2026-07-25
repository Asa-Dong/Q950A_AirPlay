package raop

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

type PCMStreamConfig struct {
	SampleRate        int
	Channels          int
	FramesPerPacket   int
	PayloadType       uint8
	InitialSeq        uint16
	InitialTimestamp  uint32
	SSRC              uint32
	RenderDelay       time.Duration
	FirstPacketMarker bool
}

type PCMStreamStats struct {
	Packets    uint64
	Frames     uint64
	Bytes      uint64
	MaxAbs     uint16
	LastMaxAbs uint16
}

type EncodedPacket struct {
	Data      []byte
	Timestamp uint32
	Frames    uint32
	Marker    bool
}

func DefaultPCMStreamConfig() PCMStreamConfig {
	ssrc := RandomSSRC()
	return PCMStreamConfig{
		SampleRate:        44100,
		Channels:          2,
		FramesPerPacket:   352,
		PayloadType:       96,
		InitialSeq:        0,
		InitialTimestamp:  0,
		SSRC:              ssrc,
		RenderDelay:       500 * time.Millisecond,
		FirstPacketMarker: true,
	}
}

func RandomSSRC() uint32 {
	var buf [4]byte
	if _, err := rand.Read(buf[:]); err != nil {
		panic(err)
	}
	return binary.BigEndian.Uint32(buf[:])
}

type SyncSender struct {
	conn           *net.UDPConn
	dest           *net.UDPAddr
	sampleRate     int
	renderDelay    time.Duration
	sequence       uint16
	lastSyncRTP    uint32
	firstSync      bool
	sentSyncPacket bool
}

func NewSyncSender(conn *net.UDPConn, dest *net.UDPAddr, sampleRate int, renderDelay time.Duration) *SyncSender {
	return &SyncSender{
		conn:        conn,
		dest:        dest,
		sampleRate:  sampleRate,
		renderDelay: renderDelay,
		firstSync:   true,
	}
}

func (c PCMStreamConfig) Validate() error {
	if c.SampleRate <= 0 {
		return errors.New("raop: sample rate must be positive")
	}
	if c.Channels <= 0 {
		return errors.New("raop: channels must be positive")
	}
	if c.FramesPerPacket <= 0 {
		return errors.New("raop: frames per packet must be positive")
	}
	if c.PayloadType > 127 {
		return errors.New("raop: payload type must fit in 7 bits")
	}
	return nil
}

func (c PCMStreamConfig) PacketPayloadBytes() int {
	return c.FramesPerPacket * c.Channels * 2
}

func (c PCMStreamConfig) PacketDuration() time.Duration {
	return time.Duration(int64(time.Second) * int64(c.FramesPerPacket) / int64(c.SampleRate))
}

func StreamPCMReader(ctx context.Context, conn *net.UDPConn, dest *net.UDPAddr, r io.Reader, cfg PCMStreamConfig) (PCMStreamStats, error) {
	return StreamPCMReaderWithSync(ctx, conn, dest, r, cfg, nil)
}

func StreamPCMReaderWithSync(ctx context.Context, conn *net.UDPConn, dest *net.UDPAddr, r io.Reader, cfg PCMStreamConfig, sync *SyncSender) (PCMStreamStats, error) {
	return StreamPCMReaderWithSyncAndHistory(ctx, conn, dest, r, cfg, sync, nil)
}

func StreamPCMReaderWithSyncAndHistory(ctx context.Context, conn *net.UDPConn, dest *net.UDPAddr, r io.Reader, cfg PCMStreamConfig, sync *SyncSender, history *PacketHistory) (PCMStreamStats, error) {
	if err := cfg.Validate(); err != nil {
		return PCMStreamStats{}, err
	}
	if conn == nil {
		return PCMStreamStats{}, errors.New("raop: RTP UDP connection is nil")
	}
	if dest == nil {
		return PCMStreamStats{}, errors.New("raop: RTP destination is nil")
	}
	if r == nil {
		return PCMStreamStats{}, errors.New("raop: PCM reader is nil")
	}

	src := make([]byte, cfg.PacketPayloadBytes())
	payload := make([]byte, len(src))
	sender := newPCMSender(cfg)
	sender.history = history
	for {
		if err := ctx.Err(); err != nil {
			return sender.stats, nil
		}
		_, err := io.ReadFull(r, src)
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return sender.stats, nil
			}
			return sender.stats, err
		}
		packetMax := maxAbsS16LE(src)
		sender.stats.LastMaxAbs = packetMax
		sender.stats.MaxAbs = max(sender.stats.MaxAbs, packetMax)
		s16LEToL16BE(payload, src)
		if err := sync.maybeSend(sender.timestamp); err != nil {
			return sender.stats, err
		}
		if err := sender.send(conn, dest, payload); err != nil {
			return sender.stats, err
		}
	}
}

func StreamPCMSilence(ctx context.Context, conn *net.UDPConn, dest *net.UDPAddr, cfg PCMStreamConfig) (PCMStreamStats, error) {
	return StreamPCMSilenceWithSync(ctx, conn, dest, cfg, nil)
}

func StreamPCMSilenceWithSync(ctx context.Context, conn *net.UDPConn, dest *net.UDPAddr, cfg PCMStreamConfig, sync *SyncSender) (PCMStreamStats, error) {
	return StreamPCMSilenceWithSyncAndHistory(ctx, conn, dest, cfg, sync, nil)
}

func StreamPCMSilenceWithSyncAndHistory(ctx context.Context, conn *net.UDPConn, dest *net.UDPAddr, cfg PCMStreamConfig, sync *SyncSender, history *PacketHistory) (PCMStreamStats, error) {
	if err := cfg.Validate(); err != nil {
		return PCMStreamStats{}, err
	}
	if conn == nil {
		return PCMStreamStats{}, errors.New("raop: RTP UDP connection is nil")
	}
	if dest == nil {
		return PCMStreamStats{}, errors.New("raop: RTP destination is nil")
	}

	payload := make([]byte, cfg.PacketPayloadBytes())
	sender := newPCMSender(cfg)
	sender.history = history
	period := cfg.PacketDuration()
	next := time.Now()
	for {
		if err := ctx.Err(); err != nil {
			return sender.stats, nil
		}
		if err := sync.maybeSend(sender.timestamp); err != nil {
			return sender.stats, err
		}
		if err := sender.send(conn, dest, payload); err != nil {
			return sender.stats, err
		}
		next = next.Add(period)
		delay := time.Until(next)
		if delay <= 0 {
			continue
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return sender.stats, nil
		case <-timer.C:
		}
	}
}

func StreamEncodedPacketsWithSync(ctx context.Context, conn *net.UDPConn, dest *net.UDPAddr, packets []EncodedPacket, cfg PCMStreamConfig, sync *SyncSender) (PCMStreamStats, error) {
	return StreamEncodedPacketsWithSyncAndHistory(ctx, conn, dest, packets, cfg, sync, nil)
}

func StreamEncodedPacketsWithSyncAndHistory(ctx context.Context, conn *net.UDPConn, dest *net.UDPAddr, packets []EncodedPacket, cfg PCMStreamConfig, sync *SyncSender, history *PacketHistory) (PCMStreamStats, error) {
	if err := cfg.Validate(); err != nil {
		return PCMStreamStats{}, err
	}
	if conn == nil {
		return PCMStreamStats{}, errors.New("raop: RTP UDP connection is nil")
	}
	if dest == nil {
		return PCMStreamStats{}, errors.New("raop: RTP destination is nil")
	}

	seq := cfg.InitialSeq
	stats := PCMStreamStats{}
	start := time.Now()
	for _, packet := range packets {
		if err := ctx.Err(); err != nil {
			return stats, nil
		}
		if err := sync.maybeSend(packet.Timestamp); err != nil {
			return stats, err
		}
		wire := buildRTPPacket(seq, packet.Timestamp, cfg.SSRC, cfg.PayloadType, packet.Data, packet.Marker && cfg.FirstPacketMarker)
		n, err := conn.WriteToUDP(wire, dest)
		if err != nil {
			return stats, err
		}
		if n != len(wire) {
			return stats, fmt.Errorf("raop: short RTP write: %d of %d bytes", n, len(wire))
		}
		history.Store(wire)
		stats.Packets++
		stats.Frames += uint64(packet.Frames)
		stats.Bytes += uint64(len(packet.Data))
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

type pcmSender struct {
	seq         uint16
	timestamp   uint32
	ssrc        uint32
	step        uint32
	payloadType uint8
	first       bool
	firstMarker bool
	stats       PCMStreamStats
	history     *PacketHistory
	wireBuf     []byte
}

func newPCMSender(cfg PCMStreamConfig) *pcmSender {
	return &pcmSender{
		seq:         cfg.InitialSeq,
		timestamp:   cfg.InitialTimestamp,
		ssrc:        cfg.SSRC,
		step:        uint32(cfg.FramesPerPacket),
		payloadType: cfg.PayloadType,
		first:       true,
		firstMarker: cfg.FirstPacketMarker,
	}
}

func (s *pcmSender) send(conn *net.UDPConn, dest *net.UDPAddr, payload []byte) error {
	s.wireBuf = buildRTPPacketInto(s.wireBuf, s.seq, s.timestamp, s.ssrc, s.payloadType, payload, s.first && s.firstMarker)
	n, err := conn.WriteToUDP(s.wireBuf, dest)
	if err != nil {
		return err
	}
	if n != len(s.wireBuf) {
		return fmt.Errorf("raop: short RTP write: %d of %d bytes", n, len(s.wireBuf))
	}
	s.history.Store(s.wireBuf)
	s.stats.Packets++
	s.stats.Frames += uint64(s.step)
	s.stats.Bytes += uint64(len(payload))
	s.seq++
	s.timestamp += s.step
	s.first = false
	return nil
}

func (s *SyncSender) maybeSend(rtpTimestamp uint32) error {
	if s == nil {
		return nil
	}
	if s.conn == nil {
		return errors.New("raop: sync UDP connection is nil")
	}
	if s.dest == nil {
		return errors.New("raop: sync destination is nil")
	}
	shouldSend := s.firstSync || !s.sentSyncPacket || rtpTimestamp-s.lastSyncRTP >= uint32(s.sampleRate)
	if !shouldSend {
		return nil
	}
	packet := buildSyncPacket(s.sequence, rtpTimestamp, unixToNTP(time.Now().Add(s.renderDelay)), s.firstSync)
	if _, err := s.conn.WriteToUDP(packet[:], s.dest); err != nil {
		return err
	}
	s.sentSyncPacket = true
	s.lastSyncRTP = rtpTimestamp
	s.sequence++
	s.firstSync = false
	return nil
}

func buildRTPPacketInto(buf []byte, seq uint16, timestamp uint32, ssrc uint32, payloadType uint8, payload []byte, marker bool) []byte {
	required := 12 + len(payload)
	if len(buf) < required {
		buf = make([]byte, required)
	} else {
		buf = buf[:required]
	}
	buf[0] = 0x80
	buf[1] = payloadType & 0x7f
	if marker {
		buf[1] |= 0x80
	}
	binary.BigEndian.PutUint16(buf[2:4], seq)
	binary.BigEndian.PutUint32(buf[4:8], timestamp)
	binary.BigEndian.PutUint32(buf[8:12], ssrc)
	copy(buf[12:], payload)
	return buf
}

func buildRTPPacket(seq uint16, timestamp uint32, ssrc uint32, payloadType uint8, payload []byte, marker bool) []byte {
	return buildRTPPacketInto(nil, seq, timestamp, ssrc, payloadType, payload, marker)
}

func buildSyncPacket(seq uint16, rtpTimestamp uint32, ntpTimestamp uint64, first bool) [20]byte {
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

func s16LEToL16BE(dst, src []byte) {
	for i := 0; i+1 < len(src) && i+1 < len(dst); i += 2 {
		dst[i], dst[i+1] = src[i+1], src[i]
	}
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
