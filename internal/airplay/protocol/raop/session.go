package raop

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net"
	"strconv"
	"time"

	bplist "q950a-airplay-output/internal/airplay/protocol/plist"
	"q950a-airplay-output/internal/airplay/protocol/rtsp"
)

const defaultUserAgent = "AirPlay/745.83"

type Device struct {
	Name string
	Host string
	Port int
	TXT  map[string]string
}

type Config struct {
	ClientInstance string
	ActiveRemote   string
	UserAgent      string
	SessionID      string
	RequestHost    string
	Timeout        time.Duration
}

type Session struct {
	device Device
	config Config
	client *rtsp.Client
	uri    string
}

func Dial(device Device, config Config) (*Session, error) {
	if device.Host == "" {
		return nil, fmt.Errorf("raop: device host is required")
	}
	if device.Port == 0 {
		return nil, fmt.Errorf("raop: device port is required")
	}
	applyConfigDefaults(&config)

	addr := net.JoinHostPort(device.Host, strconv.Itoa(device.Port))
	client, err := rtsp.Dial(addr, config.Timeout)
	if err != nil {
		return nil, err
	}

	requestHost := device.Host
	if config.RequestHost != "" {
		requestHost = config.RequestHost
	}
	return &Session{
		device: device,
		config: config,
		client: client,
		uri:    "rtsp://" + requestHost + "/" + config.SessionID,
	}, nil
}

func (s *Session) Close() error {
	return s.client.Close()
}

func (s *Session) Options() (*rtsp.Response, error) {
	challenge := make([]byte, 16)
	if _, err := rand.Read(challenge); err != nil {
		return nil, err
	}
	headers := s.baseHeaders()
	headers["Apple-Challenge"] = base64.RawStdEncoding.EncodeToString(challenge)
	return s.client.Do(rtsp.Request{
		Method:  "OPTIONS",
		URI:     "*",
		Headers: headers,
	})
}

func (s *Session) AuthSetup() (*rtsp.Response, error) {
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	body := append([]byte{0x01}, key.PublicKey().Bytes()...)
	headers := s.baseHeaders()
	headers["Content-Type"] = "application/octet-stream"
	return s.client.Do(rtsp.Request{
		Method:  "POST",
		URI:     "/auth-setup",
		Headers: headers,
		Body:    body,
	})
}

func (s *Session) SetControlCipher(cipher rtsp.ControlCipher) {
	s.client.SetControlCipher(cipher)
}

func (s *Session) PairSetup(body []byte, deviceID string, hkp int) (*rtsp.Response, error) {
	headers := s.baseHeaders()
	headers["Content-Type"] = "application/octet-stream"
	headers["X-Apple-HKP"] = strconv.Itoa(hkp)
	headers["X-Apple-Client-Name"] = "q950a-airplay-output"
	if hkp == 4 {
		headers["Content-Type"] = "application/x-apple-binary-plist"
	}
	if deviceID != "" {
		headers["X-Apple-Device-ID"] = deviceID
	}
	return s.client.Do(rtsp.Request{
		Method:  "POST",
		URI:     "/pair-setup",
		Headers: headers,
		Body:    body,
	})
}

func (s *Session) PairVerify(body []byte, deviceID string, hkp int) (*rtsp.Response, error) {
	headers := s.baseHeaders()
	headers["Content-Type"] = "application/octet-stream"
	headers["X-Apple-HKP"] = strconv.Itoa(hkp)
	headers["X-Apple-PD"] = "1"
	headers["X-Apple-Client-Name"] = "q950a-airplay-output"
	if deviceID != "" {
		headers["X-Apple-Device-ID"] = deviceID
	}
	return s.client.Do(rtsp.Request{
		Method:  "POST",
		URI:     "/pair-verify",
		Headers: headers,
		Body:    body,
	})
}

func (s *Session) FairPlaySetup(body []byte) (*rtsp.Response, error) {
	headers := s.baseHeaders()
	headers["Content-Type"] = "application/octet-stream"
	return s.client.Do(rtsp.Request{
		Method:  "POST",
		URI:     "/fp-setup",
		Headers: headers,
		Body:    body,
	})
}

func (s *Session) Info() (*rtsp.Response, error) {
	headers := s.baseHeaders()
	headers["X-Apple-ProtocolVersion"] = "1"
	return s.client.Do(rtsp.Request{
		Method:  "GET",
		URI:     "/info",
		Headers: headers,
	})
}

func (s *Session) InfoWithQualifier(qualifier string) (*rtsp.Response, error) {
	body, err := bplist.Encode(bplist.Dict{
		"qualifier": bplist.Array{qualifier},
	})
	if err != nil {
		return nil, err
	}
	headers := s.baseHeaders()
	headers["X-Apple-ProtocolVersion"] = "1"
	headers["Content-Type"] = "application/x-apple-binary-plist"
	return s.client.Do(rtsp.Request{
		Method:  "GET",
		URI:     "/info",
		Headers: headers,
		Body:    body,
	})
}

func (s *Session) AnnounceALAC(localIP string, sampleRate, channels, bitDepth, framesPerPacket int) (*rtsp.Response, error) {
	if localIP == "" {
		return nil, fmt.Errorf("raop: local IP is required for ANNOUNCE")
	}
	if framesPerPacket == 0 {
		framesPerPacket = 352
	}
	body := fmt.Sprintf(
		"v=0\r\n"+
			"o=iTunes %s 0 IN IP4 %s\r\n"+
			"s=iTunes\r\n"+
			"c=IN IP4 %s\r\n"+
			"t=0 0\r\n"+
			"m=audio 0 RTP/AVP 96\r\n"+
			"a=rtpmap:96 AppleLossless\r\n"+
			"a=fmtp:96 %d 0 %d 40 10 14 %d 255 0 0 %d\r\n"+
			"a=min-latency:%d\r\n",
		s.config.SessionID,
		localIP,
		s.device.Host,
		framesPerPacket,
		bitDepth,
		channels,
		sampleRate,
		sampleRate/4,
	)

	headers := s.baseHeaders()
	headers["Content-Type"] = "application/sdp"
	return s.client.Do(rtsp.Request{
		Method:  "ANNOUNCE",
		URI:     s.uri,
		Headers: headers,
		Body:    []byte(body),
	})
}

func (s *Session) AnnouncePCM(localIP string, sampleRate, channels, bitDepth int) (*rtsp.Response, error) {
	return s.AnnouncePCMWithPayloadType(localIP, sampleRate, channels, bitDepth, 96)
}

func (s *Session) AnnouncePCMWithPayloadType(localIP string, sampleRate, channels, bitDepth int, payloadType uint8) (*rtsp.Response, error) {
	if localIP == "" {
		return nil, fmt.Errorf("raop: local IP is required for ANNOUNCE")
	}
	codec := fmt.Sprintf("L%d", bitDepth)
	body := fmt.Sprintf(
		"v=0\r\n"+
			"o=iTunes %s 0 IN IP4 %s\r\n"+
			"s=iTunes\r\n"+
			"c=IN IP4 %s\r\n"+
			"t=0 0\r\n"+
			"m=audio 0 RTP/AVP %d\r\n"+
			"a=rtpmap:%d %s/%d/%d\r\n"+
			"a=min-latency:%d\r\n",
		s.config.SessionID,
		localIP,
		s.device.Host,
		payloadType,
		payloadType,
		codec,
		sampleRate,
		channels,
		sampleRate/4,
	)

	headers := s.baseHeaders()
	headers["Content-Type"] = "application/sdp"
	return s.client.Do(rtsp.Request{
		Method:  "ANNOUNCE",
		URI:     s.uri,
		Headers: headers,
		Body:    []byte(body),
	})
}

func (s *Session) SetupUDP(controlPort, timingPort int) (*Transport, *rtsp.Response, error) {
	headers := s.baseHeaders()
	headers["Transport"] = fmt.Sprintf(
		"RTP/AVP/UDP;unicast;interleaved=0-1;mode=record;control_port=%d;timing_port=%d",
		controlPort,
		timingPort,
	)
	resp, err := s.client.Do(rtsp.Request{
		Method:  "SETUP",
		URI:     s.uri,
		Headers: headers,
	})
	if err != nil {
		return nil, nil, err
	}
	transport := ParseTransport(resp.Headers.Get("Transport"))
	transport.Session = resp.Headers.Get("Session")
	return transport, resp, nil
}

func (s *Session) SetupBinaryPlist(body []byte, sessionID string) (*rtsp.Response, error) {
	headers := s.baseHeaders()
	headers["Content-Type"] = "application/x-apple-binary-plist"
	if sessionID != "" {
		headers["Session"] = sessionID
	}
	return s.client.Do(rtsp.Request{
		Method:  "SETUP",
		URI:     s.uri,
		Headers: headers,
		Body:    body,
	})
}

func (s *Session) Record(seq uint16, rtpTime uint32, sessionID string) (*rtsp.Response, error) {
	headers := s.baseHeaders()
	headers["Range"] = "npt=0-"
	headers["RTP-Info"] = fmt.Sprintf("seq=%d;rtptime=%d", seq, rtpTime)
	headers["X-Apple-ProtocolVersion"] = "1"
	if sessionID != "" {
		headers["Session"] = sessionID
	}
	return s.client.Do(rtsp.Request{
		Method:  "RECORD",
		URI:     s.uri,
		Headers: headers,
	})
}

func (s *Session) Flush(seq uint16, rtpTime uint32, sessionID string) (*rtsp.Response, error) {
	headers := s.baseHeaders()
	headers["RTP-Info"] = fmt.Sprintf("seq=%d;rtptime=%d", seq, rtpTime)
	if sessionID != "" {
		headers["Session"] = sessionID
	}
	return s.client.Do(rtsp.Request{
		Method:  "FLUSH",
		URI:     s.uri,
		Headers: headers,
	})
}

func (s *Session) SetVolume(db float64, sessionID string) (*rtsp.Response, error) {
	headers := s.baseHeaders()
	headers["Content-Type"] = "text/parameters"
	if sessionID != "" {
		headers["Session"] = sessionID
	}
	body := fmt.Sprintf("volume: %.2f\r\n", db)
	return s.client.Do(rtsp.Request{
		Method:  "SET_PARAMETER",
		URI:     s.uri,
		Headers: headers,
		Body:    []byte(body),
	})
}

func (s *Session) SetPeers(addresses []string, sessionID string) (*rtsp.Response, error) {
	items := make(bplist.Array, 0, len(addresses))
	for _, address := range addresses {
		items = append(items, address)
	}
	body, err := bplist.Encode(items)
	if err != nil {
		return nil, err
	}
	headers := s.baseHeaders()
	headers["Content-Type"] = "application/x-apple-binary-plist"
	if sessionID != "" {
		headers["Session"] = sessionID
	}
	return s.client.Do(rtsp.Request{
		Method:  "SETPEERS",
		URI:     "/peer-list-changed",
		Headers: headers,
		Body:    body,
	})
}

func (s *Session) Teardown(sessionID string) (*rtsp.Response, error) {
	headers := s.baseHeaders()
	if sessionID != "" {
		headers["Session"] = sessionID
	}
	return s.client.Do(rtsp.Request{
		Method:  "TEARDOWN",
		URI:     s.uri,
		Headers: headers,
	})
}

func (s *Session) baseHeaders() map[string]string {
	return map[string]string{
		"Active-Remote":   s.config.ActiveRemote,
		"Client-Instance": s.config.ClientInstance,
		"DACP-ID":         s.config.ClientInstance,
		"User-Agent":      s.config.UserAgent,
	}
}

func applyConfigDefaults(config *Config) {
	if config.ClientInstance == "" {
		config.ClientInstance = randomHex(8)
	}
	if config.ActiveRemote == "" {
		config.ActiveRemote = randomUint32Decimal()
	}
	if config.UserAgent == "" {
		config.UserAgent = defaultUserAgent
	}
	if config.SessionID == "" {
		config.SessionID = randomUint32Decimal()
	}
	if config.Timeout == 0 {
		config.Timeout = 5 * time.Second
	}
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		panic(err)
	}
	return hex.EncodeToString(buf)
}

func randomUint32Decimal() string {
	var buf [4]byte
	if _, err := rand.Read(buf[:]); err != nil {
		panic(err)
	}
	return strconv.FormatUint(uint64(binary.BigEndian.Uint32(buf[:])), 10)
}
