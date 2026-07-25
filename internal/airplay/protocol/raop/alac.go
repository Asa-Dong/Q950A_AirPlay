package raop

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
)

// StreamALACS16LEReaderWithSync reads signed 16-bit little-endian PCM and sends
// it as ALAC escape frames. Escape frames are valid Apple Lossless frames that
// store raw samples without predictor compression, which keeps the sender small
// while preserving the RAOP ALAC wire format.
func StreamALACS16LEReaderWithSync(ctx context.Context, conn *net.UDPConn, dest *net.UDPAddr, r io.Reader, cfg PCMStreamConfig, sync *SyncSender) (PCMStreamStats, error) {
	return StreamALACS16LEReaderWithSyncAndHistory(ctx, conn, dest, r, cfg, sync, nil)
}

func StreamALACS16LEReaderWithSyncAndHistory(ctx context.Context, conn *net.UDPConn, dest *net.UDPAddr, r io.Reader, cfg PCMStreamConfig, sync *SyncSender, history *PacketHistory) (PCMStreamStats, error) {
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

	encoder, err := NewALACEscapeEncoder(cfg.SampleRate, cfg.Channels, cfg.FramesPerPacket)
	if err != nil {
		return PCMStreamStats{}, err
	}

	src := make([]byte, cfg.PacketPayloadBytes())
	seq := cfg.InitialSeq
	timestamp := cfg.InitialTimestamp
	first := true
	stats := PCMStreamStats{}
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
		payload, err := encoder.EncodeS16LE(src)
		if err != nil {
			return stats, err
		}
		if err := sync.maybeSend(timestamp); err != nil {
			return stats, err
		}
		wire := buildRTPPacket(seq, timestamp, cfg.SSRC, cfg.PayloadType, payload, first && cfg.FirstPacketMarker)
		n, err := conn.WriteToUDP(wire, dest)
		if err != nil {
			return stats, err
		}
		if n != len(wire) {
			return stats, fmt.Errorf("raop: short RTP write: %d of %d bytes", n, len(wire))
		}
		history.Store(wire)
		stats.Packets++
		stats.Frames += uint64(cfg.FramesPerPacket)
		stats.Bytes += uint64(len(payload))
		seq++
		timestamp += uint32(cfg.FramesPerPacket)
		first = false
	}
}

type ALACEscapeEncoder struct {
	channels        int
	framesPerPacket int
}

func NewALACEscapeEncoder(sampleRate int, channels int, framesPerPacket int) (*ALACEscapeEncoder, error) {
	if sampleRate <= 0 {
		return nil, errors.New("raop: ALAC sample rate must be positive")
	}
	if channels != 1 && channels != 2 {
		return nil, errors.New("raop: ALAC escape encoder currently supports mono or stereo")
	}
	if framesPerPacket <= 0 {
		return nil, errors.New("raop: ALAC frames per packet must be positive")
	}
	return &ALACEscapeEncoder{
		channels:        channels,
		framesPerPacket: framesPerPacket,
	}, nil
}

func (e *ALACEscapeEncoder) EncodeS16LE(pcm []byte) ([]byte, error) {
	return e.EncodeS16LEInto(pcm, nil)
}

func (e *ALACEscapeEncoder) EncodeS16LEInto(pcm []byte, out []byte) ([]byte, error) {
	expected := e.framesPerPacket * e.channels * 2
	if len(pcm) != expected {
		return nil, fmt.Errorf("raop: ALAC PCM packet has %d bytes, want %d", len(pcm), expected)
	}

	maxBytes := expected + 16
	if len(out) < maxBytes {
		out = make([]byte, maxBytes)
	} else {
		clear(out[:maxBytes])
	}
	writer := &alacBitWriter{buf: out}
	switch e.channels {
	case 1:
		writer.write(0, 3) // single channel element
		writer.write(0, 4) // mono element tag
		e.writeMonoEscape(writer, pcm)
	case 2:
		writer.write(1, 3) // channel pair element
		writer.write(0, 4) // stereo element tag
		e.writeStereoEscape(writer, pcm)
	default:
		return nil, errors.New("raop: unsupported channel count")
	}
	writer.write(7, 3) // end of frame marker
	writer.byteAlign()
	return writer.bytes(), nil
}

func (e *ALACEscapeEncoder) writeMonoEscape(writer *alacBitWriter, pcm []byte) {
	partial := uint32(0)
	writer.write(0, 12)
	writer.write((partial<<3)|1, 4)
	for frame := 0; frame < e.framesPerPacket; frame++ {
		offset := frame * 2
		writer.write(uint32(binary.LittleEndian.Uint16(pcm[offset:offset+2])), 16)
	}
}

func (e *ALACEscapeEncoder) writeStereoEscape(writer *alacBitWriter, pcm []byte) {
	partial := uint32(0)
	writer.write(0, 12)
	writer.write((partial<<3)|1, 4)
	for frame := 0; frame < e.framesPerPacket; frame++ {
		offset := frame * 4
		writer.write(uint32(binary.LittleEndian.Uint16(pcm[offset:offset+2])), 16)
		writer.write(uint32(binary.LittleEndian.Uint16(pcm[offset+2:offset+4])), 16)
	}
}

type alacBitWriter struct {
	buf    []byte
	bitPos int
}

func newALACBitWriter(buf []byte) *alacBitWriter {
	return &alacBitWriter{buf: buf}
}

func (w *alacBitWriter) write(value uint32, bits int) {
	for i := bits - 1; i >= 0; i-- {
		if ((value >> uint(i)) & 1) != 0 {
			byteIndex := w.bitPos / 8
			bitIndex := 7 - (w.bitPos % 8)
			w.buf[byteIndex] |= 1 << uint(bitIndex)
		}
		w.bitPos++
	}
}

func (w *alacBitWriter) byteAlign() {
	if extra := w.bitPos % 8; extra != 0 {
		w.bitPos += 8 - extra
	}
}

func (w *alacBitWriter) bytes() []byte {
	return w.buf[:(w.bitPos+7)/8]
}
