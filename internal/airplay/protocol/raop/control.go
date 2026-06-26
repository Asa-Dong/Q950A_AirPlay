package raop

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

const (
	retransmitRequestPayloadType  = 85
	retransmitResponsePayloadType = 86
	packetHistorySize             = 512
)

type PacketHistory struct {
	mu      sync.RWMutex
	packets [packetHistorySize][]byte
}

func NewPacketHistory() *PacketHistory {
	return &PacketHistory{}
}

func (h *PacketHistory) Store(packet []byte) {
	if h == nil || len(packet) < 4 {
		return
	}
	seq := binary.BigEndian.Uint16(packet[2:4])
	copyPacket := append([]byte(nil), packet...)
	h.mu.Lock()
	h.packets[int(seq)%packetHistorySize] = copyPacket
	h.mu.Unlock()
}

func (h *PacketHistory) Get(seq uint16) ([]byte, bool) {
	if h == nil {
		return nil, false
	}
	h.mu.RLock()
	packet := h.packets[int(seq)%packetHistorySize]
	h.mu.RUnlock()
	if len(packet) < 4 {
		return nil, false
	}
	if binary.BigEndian.Uint16(packet[2:4]) != seq {
		return nil, false
	}
	return append([]byte(nil), packet...), true
}

type ControlStats struct {
	packets              uint64
	retransmitRequests   uint64
	retransmitPackets    uint64
	retransmitMisses     uint64
	unknownPackets       uint64
	shortPackets         uint64
	lastPayloadType      uint64
	lastRetransmitFirst  uint64
	lastRetransmitCount  uint64
	lastRetransmitMisses uint64
}

type ControlStatsSnapshot struct {
	Packets              uint64
	RetransmitRequests   uint64
	RetransmitPackets    uint64
	RetransmitMisses     uint64
	UnknownPackets       uint64
	ShortPackets         uint64
	LastPayloadType      uint8
	LastRetransmitFirst  uint16
	LastRetransmitCount  uint16
	LastRetransmitMisses uint16
}

func (s *ControlStats) Snapshot() ControlStatsSnapshot {
	if s == nil {
		return ControlStatsSnapshot{}
	}
	return ControlStatsSnapshot{
		Packets:              atomic.LoadUint64(&s.packets),
		RetransmitRequests:   atomic.LoadUint64(&s.retransmitRequests),
		RetransmitPackets:    atomic.LoadUint64(&s.retransmitPackets),
		RetransmitMisses:     atomic.LoadUint64(&s.retransmitMisses),
		UnknownPackets:       atomic.LoadUint64(&s.unknownPackets),
		ShortPackets:         atomic.LoadUint64(&s.shortPackets),
		LastPayloadType:      uint8(atomic.LoadUint64(&s.lastPayloadType)),
		LastRetransmitFirst:  uint16(atomic.LoadUint64(&s.lastRetransmitFirst)),
		LastRetransmitCount:  uint16(atomic.LoadUint64(&s.lastRetransmitCount)),
		LastRetransmitMisses: uint16(atomic.LoadUint64(&s.lastRetransmitMisses)),
	}
}

func ServeControl(ctx context.Context, conn *net.UDPConn, history *PacketHistory, stats *ControlStats) error {
	if conn == nil {
		return errors.New("raop: control UDP connection is nil")
	}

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
				return nil
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() && ctx.Err() != nil {
				return nil
			}
			return err
		}
		if stats != nil {
			atomic.AddUint64(&stats.packets, 1)
		}
		if n < 2 {
			if stats != nil {
				atomic.AddUint64(&stats.shortPackets, 1)
			}
			continue
		}
		payloadType := buf[1] & 0x7f
		if stats != nil {
			atomic.StoreUint64(&stats.lastPayloadType, uint64(payloadType))
		}
		if payloadType != retransmitRequestPayloadType {
			if stats != nil {
				atomic.AddUint64(&stats.unknownPackets, 1)
			}
			continue
		}
		req, ok := parseRetransmitRequest(buf[:n])
		if !ok {
			if stats != nil {
				atomic.AddUint64(&stats.shortPackets, 1)
			}
			continue
		}
		if stats != nil {
			atomic.AddUint64(&stats.retransmitRequests, 1)
			atomic.StoreUint64(&stats.lastRetransmitFirst, uint64(req.firstSequence))
			atomic.StoreUint64(&stats.lastRetransmitCount, uint64(req.count))
		}
		var sent uint16
		var missed uint16
		for i := uint16(0); i < req.count; i++ {
			seq := req.firstSequence + i
			packet, found := history.Get(seq)
			if !found {
				missed++
				continue
			}
			resp := buildRetransmitResponse(packet)
			if _, err := conn.WriteToUDP(resp, addr); err != nil {
				return err
			}
			sent++
		}
		if stats != nil {
			atomic.AddUint64(&stats.retransmitPackets, uint64(sent))
			atomic.AddUint64(&stats.retransmitMisses, uint64(missed))
			atomic.StoreUint64(&stats.lastRetransmitMisses, uint64(missed))
		}
	}
}

type retransmitRequest struct {
	firstSequence uint16
	count         uint16
}

func parseRetransmitRequest(data []byte) (retransmitRequest, bool) {
	if len(data) < 12 || data[0]>>6 != 2 || data[1]&0x7f != retransmitRequestPayloadType {
		return retransmitRequest{}, false
	}
	return retransmitRequest{
		firstSequence: binary.BigEndian.Uint16(data[8:10]),
		count:         binary.BigEndian.Uint16(data[10:12]),
	}, true
}

func buildRetransmitResponse(originalPacket []byte) []byte {
	resp := make([]byte, 4+len(originalPacket))
	resp[0] = 0x80
	resp[1] = 0x80 | retransmitResponsePayloadType
	if len(originalPacket) >= 4 {
		copy(resp[2:4], originalPacket[2:4])
	}
	copy(resp[4:], originalPacket)
	return resp
}
