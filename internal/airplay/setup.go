package airplay

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"time"

	bplist "q950a-airplay-output/internal/airplay/protocol/plist"
	"q950a-airplay-output/internal/airplay/protocol/raop"
)

type setupPhase1Options struct {
	TimingProtocol string
	LocalIP        string
	LocalAddresses []string
	LocalMAC       net.HardwareAddr
	DeviceID       string
	SessionUUID    string
	GroupUUID      string
	TimingPort     int
	Name           string
}

type phase1Response struct {
	EventPort           int
	TimingPort          int
	TimingPeerAddresses []string
}

type setupPhase2Options struct {
	ControlPort        int
	SampleRate         int
	FramesPerPacket    int
	StreamConnectionID uint32
	SHK                []byte
	Codec              string
}

type phase2Response struct {
	StreamType  int
	DataPort    int
	ControlPort int
	StreamID    int64
}

func buildSetupPhase1(opts setupPhase1Options) ([]byte, error) {
	if opts.DeviceID == "" {
		return nil, fmt.Errorf("airplay: setup requires deviceID")
	}
	if opts.SessionUUID == "" {
		return nil, fmt.Errorf("airplay: setup requires sessionUUID")
	}
	switch opts.TimingProtocol {
	case "NTP":
		if opts.TimingPort == 0 {
			return nil, fmt.Errorf("airplay: NTP setup requires timing port")
		}
		return bplist.Encode(bplist.Dict{
			"deviceID":       opts.DeviceID,
			"sessionUUID":    opts.SessionUUID,
			"timingPort":     uint64(opts.TimingPort),
			"timingProtocol": "NTP",
		})
	case "PTP":
		if opts.LocalIP == "" {
			return nil, fmt.Errorf("airplay: PTP setup requires local IP")
		}
		if len(opts.LocalMAC) < 6 {
			return nil, fmt.Errorf("airplay: PTP setup requires local MAC")
		}
		if opts.GroupUUID == "" {
			return nil, fmt.Errorf("airplay: PTP setup requires groupUUID")
		}
		addresses := opts.LocalAddresses
		if len(addresses) == 0 {
			addresses = []string{opts.LocalIP}
		}
		peerInfo := bplist.Dict{
			"Addresses":                         addresses,
			"ID":                                opts.SessionUUID,
			"SupportsClockPortMatchingOverride": true,
		}
		name := opts.Name
		if name == "" {
			name = "q950a-airplay-output"
		}
		return bplist.Encode(bplist.Dict{
			"name":                     name,
			"deviceID":                 opts.DeviceID,
			"sessionUUID":              opts.SessionUUID,
			"timingProtocol":           "PTP",
			"macAddress":               strings.ToLower(opts.LocalMAC.String()),
			"groupUUID":                opts.GroupUUID,
			"groupContainsGroupLeader": false,
			"timingPeerInfo":           peerInfo,
			"timingPeerList":           bplist.Array{peerInfo},
		})
	default:
		return nil, fmt.Errorf("airplay: unsupported timing protocol %q", opts.TimingProtocol)
	}
}

func parsePhase1Response(body []byte) (phase1Response, error) {
	parsed, err := bplist.Parse(body)
	if err != nil {
		return phase1Response{}, err
	}
	root, ok := parsed.(map[string]any)
	if !ok {
		return phase1Response{}, fmt.Errorf("airplay: phase1 response root is %T, not dict", parsed)
	}
	resp := phase1Response{
		EventPort:  plistInt(root["eventPort"]),
		TimingPort: plistInt(root["timingPort"]),
	}
	if peer, ok := root["timingPeerInfo"].(map[string]any); ok {
		if addresses, ok := peer["Addresses"].([]any); ok {
			for _, address := range addresses {
				if s, ok := address.(string); ok {
					resp.TimingPeerAddresses = append(resp.TimingPeerAddresses, s)
				}
			}
		}
	}
	return resp, nil
}

func buildSetupPhase2(opts setupPhase2Options) ([]byte, error) {
	if opts.ControlPort == 0 {
		return nil, fmt.Errorf("airplay: phase2 setup requires control port")
	}
	sampleRate := opts.SampleRate
	if sampleRate == 0 {
		sampleRate = 44100
	}
	framesPerPacket := opts.FramesPerPacket
	if framesPerPacket == 0 {
		framesPerPacket = 352
	}
	shk := opts.SHK
	if len(shk) == 0 {
		var err error
		shk, err = randomBytes(32)
		if err != nil {
			return nil, err
		}
	}
	if len(shk) != 32 {
		return nil, fmt.Errorf("airplay: phase2 SHK must be 32 bytes")
	}
	streamConnectionID := opts.StreamConnectionID
	if streamConnectionID == 0 {
		streamConnectionID = raop.RandomSSRC()
	}

	audioFormat := uint64(0x40000)
	compressionType := uint64(2)
	streamType := uint64(96)
	var asc any = bplist.Data(alacMagicCookie(sampleRate, 16, 40, 10, 14, 2, 255, framesPerPacket))
	switch strings.ToLower(opts.Codec) {
	case "pcm", "pcm-be", "pcm-le":
		audioFormat = 0
		compressionType = 1
		asc = nil
	case "aac", "aac-rt":
		if strings.ToLower(opts.Codec) == "aac" {
			streamType = 103
		}
		audioFormat = 0x400000
		compressionType = 3
		asc = bplist.Data([]byte{0x12, 0x10})
	}

	stream := bplist.Dict{
		"type":                    streamType,
		"audioFormat":             audioFormat,
		"audioMode":               "default",
		"sr":                      uint64(sampleRate),
		"ct":                      compressionType,
		"controlPort":             uint64(opts.ControlPort),
		"isMedia":                 true,
		"latencyMin":              uint64(sampleRate / 4),
		"latencyMax":              uint64(sampleRate * 2),
		"shk":                     bplist.Data(shk),
		"spf":                     uint64(framesPerPacket),
		"supportsDynamicStreamID": true,
		"streamConnectionID":      uint64(streamConnectionID),
	}
	if asc != nil {
		stream["asc"] = asc
	}
	return bplist.Encode(bplist.Dict{
		"streams": bplist.Array{stream},
	})
}

func parsePhase2Response(body []byte) (phase2Response, error) {
	parsed, err := bplist.Parse(body)
	if err != nil {
		return phase2Response{}, err
	}
	root, ok := parsed.(map[string]any)
	if !ok {
		return phase2Response{}, fmt.Errorf("airplay: phase2 response root is %T, not dict", parsed)
	}
	streams, ok := root["streams"].([]any)
	if !ok || len(streams) == 0 {
		return phase2Response{}, fmt.Errorf("airplay: phase2 response missing streams")
	}
	stream, ok := streams[0].(map[string]any)
	if !ok {
		return phase2Response{}, fmt.Errorf("airplay: stream response is %T, not dict", streams[0])
	}
	return phase2Response{
		StreamType:  plistInt(stream["type"]),
		DataPort:    plistInt(stream["dataPort"]),
		ControlPort: plistInt(stream["controlPort"]),
		StreamID:    plistInt64(stream["streamID"]),
	}, nil
}

func alacMagicCookie(sampleRate, bitDepth, pb, mb, kb, channels, maxRun, framesPerPacket int) []byte {
	cookie := make([]byte, 24)
	binary.BigEndian.PutUint32(cookie[0:4], uint32(framesPerPacket))
	cookie[4] = 0
	cookie[5] = byte(bitDepth)
	cookie[6] = byte(pb)
	cookie[7] = byte(mb)
	cookie[8] = byte(kb)
	cookie[9] = byte(channels)
	binary.BigEndian.PutUint16(cookie[10:12], uint16(maxRun))
	binary.BigEndian.PutUint32(cookie[12:16], 0)
	binary.BigEndian.PutUint32(cookie[16:20], 0)
	binary.BigEndian.PutUint32(cookie[20:24], uint32(sampleRate))
	return cookie
}

func plistInt(value any) int {
	return int(plistInt64(value))
}

func plistInt64(value any) int64 {
	switch v := value.(type) {
	case int:
		return int64(v)
	case int64:
		return v
	case uint64:
		if v > math.MaxInt64 {
			return 0
		}
		return int64(v)
	default:
		return 0
	}
}

func localIPv4For(host string, port int) (string, error) {
	conn, err := net.DialTimeout("udp4", net.JoinHostPort(host, strconv.Itoa(port)), 2*time.Second)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	addr, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok || addr.IP == nil {
		return "", fmt.Errorf("airplay: could not determine local IPv4 address")
	}
	return addr.IP.String(), nil
}

func ptpPeerIPs(host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		if ip4 := ip.To4(); ip4 != nil {
			return []net.IP{ip4}, nil
		}
		return nil, fmt.Errorf("airplay: PTP peer %q is not IPv4", host)
	}
	addrs, err := net.LookupIP(host)
	if err != nil {
		return nil, fmt.Errorf("airplay: resolve PTP peer %q: %w", host, err)
	}
	peers := make([]net.IP, 0, len(addrs))
	for _, ip := range addrs {
		if ip4 := ip.To4(); ip4 != nil {
			peers = append(peers, ip4)
		}
	}
	if len(peers) == 0 {
		return nil, fmt.Errorf("airplay: resolve PTP peer %q: no IPv4 address", host)
	}
	return peers, nil
}

func joinIPs(ips []net.IP) string {
	parts := make([]string, 0, len(ips))
	for _, ip := range ips {
		parts = append(parts, ip.String())
	}
	return strings.Join(parts, ",")
}

func localHardwareAddrForIP(ip string) (net.HardwareAddr, string, error) {
	target := net.ParseIP(ip).To4()
	if target == nil {
		return nil, "", fmt.Errorf("airplay: invalid local IPv4 address %q", ip)
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, "", err
	}
	for _, iface := range ifaces {
		if len(iface.HardwareAddr) < 6 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var candidate net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				candidate = v.IP
			case *net.IPAddr:
				candidate = v.IP
			}
			if candidate != nil && candidate.To4().Equal(target) {
				return iface.HardwareAddr, iface.Name, nil
			}
		}
	}
	return nil, "", fmt.Errorf("airplay: could not find local MAC for %s", ip)
}

func localTimingAddresses(ifaceName string, ipv4 string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, 2)
	add := func(addr string) {
		if addr == "" || seen[addr] {
			return
		}
		seen[addr] = true
		out = append(out, addr)
	}
	add(ipv4)

	iface, err := net.InterfaceByName(ifaceName)
	if err != nil {
		return out
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return out
	}
	for _, addr := range addrs {
		var ip net.IP
		switch v := addr.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if ip == nil || ip.To4() != nil || ip.IsLoopback() {
			continue
		}
		if ip.IsLinkLocalUnicast() {
			add(ip.String())
		}
	}
	return out
}

func clockIDFromMAC(mac net.HardwareAddr) uint64 {
	var clock [8]byte
	copy(clock[0:6], mac[0:6])
	clock[6] = 0x00
	clock[7] = 0x08
	return binary.BigEndian.Uint64(clock[:])
}

func localUDPPort(conn *net.UDPConn) int {
	if conn == nil {
		return 0
	}
	addr, _ := conn.LocalAddr().(*net.UDPAddr)
	if addr == nil {
		return 0
	}
	return addr.Port
}

func randomUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08X-%04X-%04X-%04X-%012X",
		binary.BigEndian.Uint32(b[0:4]),
		binary.BigEndian.Uint16(b[4:6]),
		binary.BigEndian.Uint16(b[6:8]),
		binary.BigEndian.Uint16(b[8:10]),
		b[10:16],
	), nil
}

func randomBytes(n int) ([]byte, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	return buf, nil
}
