package mdns

import (
	"encoding/binary"
	"fmt"
	"net"
	"strings"
)

const (
	typeA    uint16 = 1
	typePTR  uint16 = 12
	typeTXT  uint16 = 16
	typeAAAA uint16 = 28
	typeSRV  uint16 = 33

	classIN uint16 = 1
	quBit   uint16 = 0x8000
)

type message struct {
	records []resourceRecord
}

type resourceRecord struct {
	Name string
	Type uint16
	PTR  string
	TXT  []string
	SRV  srvRecord
	IP   net.IP
}

type srvRecord struct {
	Priority uint16
	Weight   uint16
	Port     uint16
	Target   string
}

func buildPTRQuery(serviceTypes []string, unicastResponse bool) ([]byte, error) {
	var buf []byte
	buf = appendUint16(buf, 0)
	buf = appendUint16(buf, 0)
	buf = appendUint16(buf, uint16(len(serviceTypes)))
	buf = appendUint16(buf, 0)
	buf = appendUint16(buf, 0)
	buf = appendUint16(buf, 0)

	for _, serviceType := range serviceTypes {
		name := normalizeServiceType(serviceType)
		encoded, err := encodeName(name)
		if err != nil {
			return nil, err
		}
		buf = append(buf, encoded...)
		buf = appendUint16(buf, typePTR)
		qclass := classIN
		if unicastResponse {
			qclass |= quBit
		}
		buf = appendUint16(buf, qclass)
	}
	return buf, nil
}

func parseMessage(data []byte) (message, error) {
	if len(data) < 12 {
		return message{}, fmt.Errorf("dns: short message")
	}
	qdCount := int(binary.BigEndian.Uint16(data[4:6]))
	anCount := int(binary.BigEndian.Uint16(data[6:8]))
	nsCount := int(binary.BigEndian.Uint16(data[8:10]))
	arCount := int(binary.BigEndian.Uint16(data[10:12]))

	off := 12
	for i := 0; i < qdCount; i++ {
		var err error
		_, off, err = parseName(data, off)
		if err != nil {
			return message{}, err
		}
		if off+4 > len(data) {
			return message{}, fmt.Errorf("dns: truncated question")
		}
		off += 4
	}

	total := anCount + nsCount + arCount
	records := make([]resourceRecord, 0, total)
	for i := 0; i < total; i++ {
		rr, next, err := parseResourceRecord(data, off)
		if err != nil {
			return message{}, err
		}
		off = next
		records = append(records, rr)
	}
	return message{records: records}, nil
}

func parseResourceRecord(data []byte, off int) (resourceRecord, int, error) {
	name, off, err := parseName(data, off)
	if err != nil {
		return resourceRecord{}, 0, err
	}
	if off+10 > len(data) {
		return resourceRecord{}, 0, fmt.Errorf("dns: truncated resource record")
	}

	rrType := binary.BigEndian.Uint16(data[off : off+2])
	rdLen := int(binary.BigEndian.Uint16(data[off+8 : off+10]))
	off += 10
	if off+rdLen > len(data) {
		return resourceRecord{}, 0, fmt.Errorf("dns: truncated rdata")
	}

	rr := resourceRecord{Name: name, Type: rrType}
	rdataOff := off
	rdata := data[off : off+rdLen]
	next := off + rdLen

	switch rrType {
	case typePTR:
		rr.PTR, _, err = parseName(data, rdataOff)
	case typeSRV:
		if len(rdata) < 6 {
			return resourceRecord{}, 0, fmt.Errorf("dns: truncated srv rdata")
		}
		rr.SRV.Priority = binary.BigEndian.Uint16(rdata[0:2])
		rr.SRV.Weight = binary.BigEndian.Uint16(rdata[2:4])
		rr.SRV.Port = binary.BigEndian.Uint16(rdata[4:6])
		rr.SRV.Target, _, err = parseName(data, rdataOff+6)
	case typeTXT:
		rr.TXT = parseTXT(rdata)
	case typeA:
		if len(rdata) == net.IPv4len {
			rr.IP = append(net.IP(nil), rdata...)
		}
	case typeAAAA:
		if len(rdata) == net.IPv6len {
			rr.IP = append(net.IP(nil), rdata...)
		}
	}
	if err != nil {
		return resourceRecord{}, 0, err
	}
	return rr, next, nil
}

func parseName(data []byte, off int) (string, int, error) {
	labels := make([]string, 0, 4)
	visited := 0
	next := off
	jumped := false

	for {
		if off >= len(data) {
			return "", 0, fmt.Errorf("dns: truncated name")
		}
		if visited > len(data) {
			return "", 0, fmt.Errorf("dns: compression loop")
		}
		visited++

		length := int(data[off])
		switch length & 0xC0 {
		case 0x00:
			off++
			if length == 0 {
				if !jumped {
					next = off
				}
				return strings.Join(labels, ".") + ".", next, nil
			}
			if off+length > len(data) {
				return "", 0, fmt.Errorf("dns: truncated label")
			}
			labels = append(labels, string(data[off:off+length]))
			off += length
			if !jumped {
				next = off
			}
		case 0xC0:
			if off+1 >= len(data) {
				return "", 0, fmt.Errorf("dns: truncated pointer")
			}
			ptr := int(binary.BigEndian.Uint16(data[off:off+2]) & 0x3FFF)
			if ptr >= len(data) {
				return "", 0, fmt.Errorf("dns: pointer out of range")
			}
			if !jumped {
				next = off + 2
			}
			off = ptr
			jumped = true
		default:
			return "", 0, fmt.Errorf("dns: unsupported label type")
		}
	}
}

func encodeName(name string) ([]byte, error) {
	name = strings.TrimSuffix(name, ".")
	if name == "" {
		return []byte{0}, nil
	}
	var out []byte
	for _, label := range strings.Split(name, ".") {
		if len(label) > 63 {
			return nil, fmt.Errorf("dns: label too long: %q", label)
		}
		out = append(out, byte(len(label)))
		out = append(out, label...)
	}
	out = append(out, 0)
	return out, nil
}

func parseTXT(data []byte) []string {
	var out []string
	for len(data) > 0 {
		n := int(data[0])
		data = data[1:]
		if n > len(data) {
			break
		}
		out = append(out, string(data[:n]))
		data = data[n:]
	}
	return out
}

func appendUint16(buf []byte, v uint16) []byte {
	return append(buf, byte(v>>8), byte(v))
}
