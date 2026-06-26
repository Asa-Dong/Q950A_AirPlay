package raop

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"sync/atomic"
	"time"
)

const (
	timingRequestPayloadType  = 82
	timingResponsePayloadType = 83
	ntpEpochOffsetSeconds     = 2208988800
)

// ServeTiming responds to RAOP NTP-style timing requests on conn until ctx is
// canceled or the socket is closed. Receivers use this to confirm that the
// sender is a clock reference before and during playback.
func ServeTiming(ctx context.Context, conn *net.UDPConn) error {
	return ServeTimingWithStats(ctx, conn, nil)
}

type TimingStats struct {
	requests  uint64
	responses uint64
	unknown   uint64
}

type TimingStatsSnapshot struct {
	Requests  uint64
	Responses uint64
	Unknown   uint64
}

func (s *TimingStats) Snapshot() TimingStatsSnapshot {
	if s == nil {
		return TimingStatsSnapshot{}
	}
	return TimingStatsSnapshot{
		Requests:  atomic.LoadUint64(&s.requests),
		Responses: atomic.LoadUint64(&s.responses),
		Unknown:   atomic.LoadUint64(&s.unknown),
	}
}

func ServeTimingWithStats(ctx context.Context, conn *net.UDPConn, stats *TimingStats) error {
	if conn == nil {
		return errors.New("raop: timing UDP connection is nil")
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

	var buf [64]byte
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
		resp, ok := timingResponse(buf[:n], time.Now())
		if !ok {
			if stats != nil {
				atomic.AddUint64(&stats.unknown, 1)
			}
			continue
		}
		if stats != nil {
			atomic.AddUint64(&stats.requests, 1)
		}
		if _, err := conn.WriteToUDP(resp[:], addr); err != nil {
			return err
		}
		if stats != nil {
			atomic.AddUint64(&stats.responses, 1)
		}
	}
}

func timingResponse(req []byte, recvTime time.Time) ([32]byte, bool) {
	var resp [32]byte
	if len(req) < 32 || req[0]>>6 != 2 || req[1]&0x7f != timingRequestPayloadType {
		return resp, false
	}
	sendTime := time.Now()
	resp[0] = 0x80
	resp[1] = timingResponsePayloadType | 0x80
	copy(resp[2:4], req[2:4])
	copy(resp[8:16], req[24:32])
	binary.BigEndian.PutUint64(resp[16:24], unixToNTP(recvTime))
	binary.BigEndian.PutUint64(resp[24:32], unixToNTP(sendTime))
	return resp, true
}

func unixToNTP(t time.Time) uint64 {
	sec := uint64(t.Unix()) + ntpEpochOffsetSeconds
	nsec := uint64(t.Nanosecond())
	frac := (nsec << 32) / uint64(time.Second)
	return sec<<32 | frac
}
