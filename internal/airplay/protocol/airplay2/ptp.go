package airplay2

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

const (
	PTPEventPort   = 319
	PTPGeneralPort = 320

	ptpMsgSync                = 0x00
	ptpMsgDelayReq            = 0x01
	ptpMsgPDelayReq           = 0x02
	ptpMsgPDelayResp          = 0x03
	ptpMsgFollowUp            = 0x08
	ptpMsgDelayResp           = 0x09
	ptpMsgPDelayRespFollowUp  = 0x0a
	ptpMsgAnnounce            = 0x0b
	ptpMsgSignaling           = 0x0c
	ptpHeaderLen              = 34
	ptpTimestampLen           = 10
	ptpFollowUpInfoTLVPayload = 28

	ptpFlagTimescale = 1 << 3
	ptpFlagTwoStep   = 1 << 9
	ptpFlagUnicast   = 1 << 10

	ptpPortNumber = 0x8006
)

type PTPMaster struct {
	eventConn    *net.UDPConn
	generalConn  *net.UDPConn
	peers        []*net.UDPAddr
	clockID      uint64
	syncSeq      uint16
	announceSeq  uint16
	signalSeq    uint16
	mu           sync.Mutex
	peerPorts    map[string][10]byte
	stats        PTPStats
	syncBuf      [44]byte
	followBuf    [96]byte
	announceBuf  [76]byte
	signalingBuf [106]byte
	apple01Buf   [26]byte
	apple05Buf   [36]byte
}

type PTPStats struct {
	syncSent           uint64
	followUpSent       uint64
	announceSent       uint64
	signalingSent      uint64
	delayReqReceived   uint64
	delayRespSent      uint64
	pDelayReqReceived  uint64
	pDelayRespSent     uint64
	pDelayFollowUpSent uint64
	announceReceived   uint64
	unknownReceived    uint64
	shortReceived      uint64
}

type PTPStatsSnapshot struct {
	SyncSent           uint64
	FollowUpSent       uint64
	AnnounceSent       uint64
	SignalingSent      uint64
	DelayReqReceived   uint64
	DelayRespSent      uint64
	PDelayReqReceived  uint64
	PDelayRespSent     uint64
	PDelayFollowUpSent uint64
	AnnounceReceived   uint64
	UnknownReceived    uint64
	ShortReceived      uint64
}

func (s *PTPStats) Snapshot() PTPStatsSnapshot {
	if s == nil {
		return PTPStatsSnapshot{}
	}
	return PTPStatsSnapshot{
		SyncSent:           atomic.LoadUint64(&s.syncSent),
		FollowUpSent:       atomic.LoadUint64(&s.followUpSent),
		AnnounceSent:       atomic.LoadUint64(&s.announceSent),
		SignalingSent:      atomic.LoadUint64(&s.signalingSent),
		DelayReqReceived:   atomic.LoadUint64(&s.delayReqReceived),
		DelayRespSent:      atomic.LoadUint64(&s.delayRespSent),
		PDelayReqReceived:  atomic.LoadUint64(&s.pDelayReqReceived),
		PDelayRespSent:     atomic.LoadUint64(&s.pDelayRespSent),
		PDelayFollowUpSent: atomic.LoadUint64(&s.pDelayFollowUpSent),
		AnnounceReceived:   atomic.LoadUint64(&s.announceReceived),
		UnknownReceived:    atomic.LoadUint64(&s.unknownReceived),
		ShortReceived:      atomic.LoadUint64(&s.shortReceived),
	}
}

func StartPTPMaster(ctx context.Context, peerIPs []net.IP, clockID uint64) (*PTPMaster, error) {
	if clockID == 0 {
		return nil, errors.New("airplay2: PTP clockID is required")
	}
	eventConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: PTPEventPort})
	if err != nil {
		return nil, fmt.Errorf("airplay2: bind PTP event UDP %d failed: %w", PTPEventPort, err)
	}
	generalConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: PTPGeneralPort})
	if err != nil {
		eventConn.Close()
		return nil, fmt.Errorf("airplay2: bind PTP general UDP %d failed: %w", PTPGeneralPort, err)
	}
	if err := setUDPTTL(eventConn, 255); err != nil {
		eventConn.Close()
		generalConn.Close()
		return nil, err
	}
	if err := setUDPNoChecksum(eventConn); err != nil {
		eventConn.Close()
		generalConn.Close()
		return nil, err
	}
	if err := setUDPTTL(generalConn, 255); err != nil {
		eventConn.Close()
		generalConn.Close()
		return nil, err
	}
	if err := setUDPNoChecksum(generalConn); err != nil {
		eventConn.Close()
		generalConn.Close()
		return nil, err
	}

	peers := make([]*net.UDPAddr, 0, len(peerIPs))
	seen := map[string]bool{}
	for _, ip := range peerIPs {
		ip4 := ip.To4()
		if ip4 == nil {
			continue
		}
		key := ip4.String()
		if seen[key] {
			continue
		}
		seen[key] = true
		peers = append(peers, &net.UDPAddr{IP: ip4})
	}
	if len(peers) == 0 {
		eventConn.Close()
		generalConn.Close()
		return nil, errors.New("airplay2: at least one IPv4 PTP peer is required")
	}

	m := &PTPMaster{
		eventConn:   eventConn,
		generalConn: generalConn,
		peers:       peers,
		clockID:     clockID,
		peerPorts:   make(map[string][10]byte),
	}
	go m.run(ctx)
	return m, nil
}

func setUDPTTL(conn *net.UDPConn, ttl int) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return fmt.Errorf("airplay2: get UDP raw conn: %w", err)
	}
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		sockErr = unix.SetsockoptInt(int(fd), unix.IPPROTO_IP, unix.IP_TTL, ttl)
	}); err != nil {
		return fmt.Errorf("airplay2: set UDP TTL: %w", err)
	}
	if sockErr != nil {
		return fmt.Errorf("airplay2: set UDP TTL: %w", sockErr)
	}
	return nil
}

func setUDPNoChecksum(conn *net.UDPConn) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return fmt.Errorf("airplay2: get UDP raw conn: %w", err)
	}
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		sockErr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_NO_CHECK, 1)
	}); err != nil {
		return fmt.Errorf("airplay2: set UDP no-checksum: %w", err)
	}
	if sockErr != nil {
		return fmt.Errorf("airplay2: set UDP no-checksum: %w", sockErr)
	}
	return nil
}

func (m *PTPMaster) Close() {
	if m == nil {
		return
	}
	if m.eventConn != nil {
		_ = m.eventConn.Close()
	}
	if m.generalConn != nil {
		_ = m.generalConn.Close()
	}
}

func (m *PTPMaster) Stats() PTPStatsSnapshot {
	if m == nil {
		return PTPStatsSnapshot{}
	}
	return m.stats.Snapshot()
}

func (m *PTPMaster) run(ctx context.Context) {
	go m.readLoop(ctx, m.eventConn, true)
	go m.readLoop(ctx, m.generalConn, false)

	for i := 0; i < 2; i++ {
		m.sendAnnounceToAll()
		m.sendSignalingToAll()
		time.Sleep(50 * time.Millisecond)
		m.sendSyncToAll()
		time.Sleep(125 * time.Millisecond)
	}

	ticker := time.NewTicker(125 * time.Millisecond)
	defer ticker.Stop()
	announceCounter := 0
	for {
		select {
		case <-ctx.Done():
			m.Close()
			return
		case <-ticker.C:
			m.sendSyncToAll()
			announceCounter++
			if announceCounter >= 2 {
				announceCounter = 0
				m.sendAnnounceToAll()
				m.sendSignalingToAll()
			}
		}
	}
}

func (m *PTPMaster) readLoop(ctx context.Context, conn *net.UDPConn, event bool) {
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.SetReadDeadline(time.Now())
		case <-done:
		}
	}()
	defer close(done)

	var buf [1500]byte
	for {
		n, addr, err := conn.ReadFromUDP(buf[:])
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() && ctx.Err() != nil {
				return
			}
			return
		}
		m.handlePacket(buf[:n], addr, event)
	}
}

func (m *PTPMaster) handlePacket(packet []byte, addr *net.UDPAddr, event bool) {
	if len(packet) < ptpHeaderLen {
		atomic.AddUint64(&m.stats.shortReceived, 1)
		return
	}
	msgType := packet[0] & 0x0f
	seq := binary.BigEndian.Uint16(packet[30:32])
	m.rememberPeerPort(addr.IP, packet[20:30])
	switch msgType {
	case ptpMsgDelayReq:
		atomic.AddUint64(&m.stats.delayReqReceived, 1)
		m.sendDelayResp(addr.IP, seq, packet[20:30])
	case ptpMsgPDelayReq:
		atomic.AddUint64(&m.stats.pDelayReqReceived, 1)
		m.sendPDelayResp(addr.IP, seq, packet[20:30])
	case ptpMsgAnnounce:
		atomic.AddUint64(&m.stats.announceReceived, 1)
	default:
		_ = event
		atomic.AddUint64(&m.stats.unknownReceived, 1)
	}
}

func (m *PTPMaster) sendSyncToAll() {
	m.syncSeq++
	seq := m.syncSeq

	sync := m.syncBuf[:]
	header(sync[:ptpHeaderLen], ptpMsgSync, uint16(len(sync)), m.clockID, seq, -3, 0, ptpFlagUnicast|ptpFlagTimescale|ptpFlagTwoStep)
	zero := zeroTimestamp()
	copy(sync[ptpHeaderLen:], zero[:])

	follow := m.followBuf[:]

	for _, peer := range m.peers {
		eventDest := &net.UDPAddr{IP: peer.IP, Port: PTPEventPort}
		generalDest := &net.UDPAddr{IP: peer.IP, Port: PTPGeneralPort}
		syncTime := time.Now()
		if _, err := m.eventConn.WriteToUDP(sync, eventDest); err == nil {
			atomic.AddUint64(&m.stats.syncSent, 1)
		}
		followPacket := fillFollowUpPacket(follow, m.clockID, seq, syncTime)
		if _, err := m.generalConn.WriteToUDP(followPacket, generalDest); err == nil {
			atomic.AddUint64(&m.stats.followUpSent, 1)
		}
	}
}

func fillFollowUpPacket(follow []byte, clockID uint64, seq uint16, syncTime time.Time) []byte {
	if len(follow) < 96 {
		follow = make([]byte, 96)
	} else {
		follow = follow[:96]
	}
	header(follow[:ptpHeaderLen], ptpMsgFollowUp, uint16(len(follow)), clockID, seq, -3, 2, ptpFlagUnicast|ptpFlagTimescale)
	correction := uint64(time.Since(syncTime).Nanoseconds())
	binary.BigEndian.PutUint64(follow[8:16], correction)
	ts := ptpTimestamp(syncTime)
	copy(follow[ptpHeaderLen:ptpHeaderLen+ptpTimestampLen], ts[:])
	offset := ptpHeaderLen + ptpTimestampLen
	writeFollowUpInfoTLV(follow[offset:])
	offset += 32
	writeAppleClockIDTLV(follow[offset:], clockID)
	return follow
}

func makeFollowUpPacket(clockID uint64, seq uint16, syncTime time.Time) []byte {
	return fillFollowUpPacket(nil, clockID, seq, syncTime)
}

func (m *PTPMaster) sendAnnounceToAll() {
	m.announceSeq++
	packet := m.announceBuf[:]
	header(packet[:ptpHeaderLen], ptpMsgAnnounce, uint16(len(packet)), m.clockID, m.announceSeq, -2, 5, ptpFlagUnicast|ptpFlagTimescale)
	zero := zeroTimestamp()
	copy(packet[34:44], zero[:])
	binary.BigEndian.PutUint16(packet[44:46], 37)
	packet[47] = 0xf8
	packet[48] = 0xf8
	packet[49] = 0x21
	binary.BigEndian.PutUint16(packet[50:52], 0x436a)
	packet[52] = 0xeb
	binary.BigEndian.PutUint64(packet[53:61], m.clockID)
	packet[63] = 0xa0
	writePathTraceTLV(packet[64:], m.clockID)

	for _, peer := range m.peers {
		dest := &net.UDPAddr{IP: peer.IP, Port: PTPGeneralPort}
		if _, err := m.generalConn.WriteToUDP(packet, dest); err == nil {
			atomic.AddUint64(&m.stats.announceSent, 1)
		}
	}
}

func (m *PTPMaster) sendSignalingToAll() {
	m.signalSeq++
	apple01 := fillAppleTLV(m.apple01Buf[:], []byte{0x00, 0x00, 0x01}, 16)
	apple05 := fillAppleTLV(m.apple05Buf[:], []byte{0x00, 0x00, 0x05}, 26)
	packet := m.signalingBuf[:]
	header(packet[:ptpHeaderLen], ptpMsgSignaling, uint16(len(packet)), m.clockID, m.signalSeq, -128, 5, ptpFlagUnicast|ptpFlagTimescale)

	for _, peer := range m.peers {
		target := m.peerPort(peer.IP)
		copy(packet[ptpHeaderLen:ptpHeaderLen+10], target[:])
		offset := ptpHeaderLen + 10
		copy(packet[offset:], apple01)
		offset += len(apple01)
		copy(packet[offset:], apple05)

		dest := &net.UDPAddr{IP: peer.IP, Port: PTPGeneralPort}
		if _, err := m.generalConn.WriteToUDP(packet, dest); err == nil {
			atomic.AddUint64(&m.stats.signalingSent, 1)
		}
	}
}

func (m *PTPMaster) rememberPeerPort(ip net.IP, portIdentity []byte) {
	if len(portIdentity) != 10 {
		return
	}
	var id [10]byte
	copy(id[:], portIdentity)
	m.mu.Lock()
	m.peerPorts[ip.String()] = id
	m.mu.Unlock()
}

func (m *PTPMaster) peerPort(ip net.IP) [10]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.peerPorts[ip.String()]
}

func (m *PTPMaster) sendDelayResp(ip net.IP, seq uint16, requestingPortIdentity []byte) {
	packet := make([]byte, ptpHeaderLen+ptpTimestampLen+10)
	header(packet[:ptpHeaderLen], ptpMsgDelayResp, uint16(len(packet)), m.clockID, seq, -3, 3, ptpFlagUnicast|ptpFlagTimescale|ptpFlagTwoStep)
	ts := ptpNow()
	copy(packet[ptpHeaderLen:ptpHeaderLen+ptpTimestampLen], ts[:])
	copy(packet[ptpHeaderLen+ptpTimestampLen:], requestingPortIdentity)
	dest := &net.UDPAddr{IP: ip, Port: PTPGeneralPort}
	if _, err := m.generalConn.WriteToUDP(packet, dest); err == nil {
		atomic.AddUint64(&m.stats.delayRespSent, 1)
	}
}

func (m *PTPMaster) sendPDelayResp(ip net.IP, seq uint16, requestingPortIdentity []byte) {
	ts := ptpNow()
	resp := make([]byte, ptpHeaderLen+ptpTimestampLen+10)
	header(resp[:ptpHeaderLen], ptpMsgPDelayResp, uint16(len(resp)), m.clockID, seq, -3, 0, ptpFlagUnicast|ptpFlagTimescale|ptpFlagTwoStep)
	copy(resp[ptpHeaderLen:ptpHeaderLen+ptpTimestampLen], ts[:])
	copy(resp[ptpHeaderLen+ptpTimestampLen:], requestingPortIdentity)
	eventDest := &net.UDPAddr{IP: ip, Port: PTPEventPort}
	if _, err := m.eventConn.WriteToUDP(resp, eventDest); err == nil {
		atomic.AddUint64(&m.stats.pDelayRespSent, 1)
	}

	follow := make([]byte, ptpHeaderLen+ptpTimestampLen+10)
	header(follow[:ptpHeaderLen], ptpMsgPDelayRespFollowUp, uint16(len(follow)), m.clockID, seq, -3, 0, ptpFlagUnicast|ptpFlagTimescale)
	copy(follow[ptpHeaderLen:ptpHeaderLen+ptpTimestampLen], ts[:])
	copy(follow[ptpHeaderLen+ptpTimestampLen:], requestingPortIdentity)
	generalDest := &net.UDPAddr{IP: ip, Port: PTPGeneralPort}
	if _, err := m.generalConn.WriteToUDP(follow, generalDest); err == nil {
		atomic.AddUint64(&m.stats.pDelayFollowUpSent, 1)
	}
}

func header(dst []byte, msgType byte, length uint16, clockID uint64, seq uint16, logInterval int8, controlField byte, flags uint16) {
	dst[0] = msgType | 0x10
	dst[1] = 0x02
	binary.BigEndian.PutUint16(dst[2:4], length)
	dst[4] = 0
	binary.BigEndian.PutUint16(dst[6:8], flags)
	binary.BigEndian.PutUint64(dst[8:16], 0)
	binary.BigEndian.PutUint64(dst[20:28], clockID)
	binary.BigEndian.PutUint16(dst[28:30], ptpPortNumber)
	binary.BigEndian.PutUint16(dst[30:32], seq)
	dst[32] = controlField
	dst[33] = byte(logInterval)
}

var ptpEpoch = time.Now()

func ptpNow() [10]byte {
	return ptpTimestamp(time.Now())
}

func ptpTimestamp(t time.Time) [10]byte {
	ns := ptpClockNSAt(t)
	sec := ns / uint64(time.Second)
	nsec := uint32(ns % uint64(time.Second))
	var out [10]byte
	out[0] = byte(sec >> 40)
	out[1] = byte(sec >> 32)
	out[2] = byte(sec >> 24)
	out[3] = byte(sec >> 16)
	out[4] = byte(sec >> 8)
	out[5] = byte(sec)
	binary.BigEndian.PutUint32(out[6:10], nsec)
	return out
}

func ptpClockNSAfter(d time.Duration) uint64 {
	return ptpClockNSAt(time.Now().Add(d))
}

func ptpClockNSAt(t time.Time) uint64 {
	elapsed := t.Sub(ptpEpoch)
	if elapsed < 0 {
		return 0
	}
	return uint64(elapsed)
}

func zeroTimestamp() [10]byte {
	return [10]byte{}
}

func writeFollowUpInfoTLV(dst []byte) {
	binary.BigEndian.PutUint16(dst[0:2], 0x0003)
	binary.BigEndian.PutUint16(dst[2:4], ptpFollowUpInfoTLVPayload)
	copy(dst[4:7], []byte{0x00, 0x80, 0xc2})
	copy(dst[7:10], []byte{0x00, 0x00, 0x01})
}

func writeAppleClockIDTLV(dst []byte, clockID uint64) {
	binary.BigEndian.PutUint16(dst[0:2], 0x0003)
	binary.BigEndian.PutUint16(dst[2:4], 16)
	copy(dst[4:7], []byte{0x00, 0x0d, 0x93})
	copy(dst[7:10], []byte{0x00, 0x00, 0x04})
	binary.BigEndian.PutUint64(dst[10:18], clockID)
}

func writePathTraceTLV(dst []byte, clockID uint64) {
	binary.BigEndian.PutUint16(dst[0:2], 0x0008)
	binary.BigEndian.PutUint16(dst[2:4], 8)
	binary.BigEndian.PutUint64(dst[4:12], clockID)
}

func fillAppleTLV(out []byte, subtype []byte, payloadLen int) []byte {
	totalLen := 4 + 3 + 3 + payloadLen
	if len(out) < totalLen {
		out = make([]byte, totalLen)
	} else {
		out = out[:totalLen]
		clear(out)
	}
	binary.BigEndian.PutUint16(out[0:2], 0x0003)
	binary.BigEndian.PutUint16(out[2:4], uint16(6+payloadLen))
	copy(out[4:7], []byte{0x00, 0x0d, 0x93})
	copy(out[7:10], subtype)
	return out
}

func appleTLV(subtype []byte, payload []byte) []byte {
	out := fillAppleTLV(nil, subtype, len(payload))
	copy(out[10:], payload)
	return out
}
