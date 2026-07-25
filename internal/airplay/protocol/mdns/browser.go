package mdns

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	defaultTimeout = 3 * time.Second
	multicastAddr  = "224.0.0.251:5353"
)

type Mode string

const (
	ModeAuto      Mode = "auto"
	ModeUnicast   Mode = "unicast"
	ModeMulticast Mode = "multicast"
)

type Browser struct {
	Timeout time.Duration
	Mode    Mode
}

type Service struct {
	Instance string
	Service  string
	Host     string
	Port     int
	Priority int
	Weight   int
	Text     []string
	TXT      map[string]string
	Addrs    []net.IP
}

func (b Browser) Browse(ctx context.Context, serviceTypes ...string) ([]Service, error) {
	if len(serviceTypes) == 0 {
		return nil, fmt.Errorf("mdns: at least one service type is required")
	}
	timeout := b.Timeout
	if timeout == 0 {
		timeout = defaultTimeout
	}
	mode := b.Mode
	if mode == "" {
		mode = ModeAuto
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	state := newBrowseState(serviceTypes)
	messages := make(chan message, 32)
	errs := make(chan error, 4)

	var wg sync.WaitGroup
	switch mode {
	case ModeAuto:
		wg.Add(2)
		go func() {
			defer wg.Done()
			b.browseUnicast(ctx, serviceTypes, messages, errs)
		}()
		go func() {
			defer wg.Done()
			b.browseMulticast(ctx, serviceTypes, messages, errs)
		}()
	case ModeUnicast:
		wg.Add(1)
		go func() {
			defer wg.Done()
			b.browseUnicast(ctx, serviceTypes, messages, errs)
		}()
	case ModeMulticast:
		wg.Add(1)
		go func() {
			defer wg.Done()
			b.browseMulticast(ctx, serviceTypes, messages, errs)
		}()
	default:
		return nil, fmt.Errorf("mdns: unsupported mode %q", mode)
	}

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	var collectedErrs []error
	for {
		select {
		case msg := <-messages:
			state.addMessage(msg)
		case err := <-errs:
			if err != nil {
				collectedErrs = append(collectedErrs, err)
			}
		case <-done:
			drainMessages(state, messages)
			services := state.services()
			if len(services) == 0 && mode != ModeAuto && len(collectedErrs) > 0 {
				return nil, errors.Join(collectedErrs...)
			}
			return services, nil
		case <-ctx.Done():
			drainMessages(state, messages)
			return state.services(), nil
		}
	}
}

func drainMessages(state *browseState, messages <-chan message) {
	for {
		select {
		case msg := <-messages:
			state.addMessage(msg)
		default:
			return
		}
	}
}

func (b Browser) browseUnicast(ctx context.Context, serviceTypes []string, messages chan<- message, errs chan<- error) {
	conn, err := net.ListenPacket("udp4", "0.0.0.0:0")
	if err != nil {
		sendErr(ctx, errs, err)
		return
	}
	defer conn.Close()

	query, err := buildPTRQuery(serviceTypes, true)
	if err != nil {
		sendErr(ctx, errs, err)
		return
	}
	dst, err := net.ResolveUDPAddr("udp4", multicastAddr)
	if err != nil {
		sendErr(ctx, errs, err)
		return
	}
	if _, err := conn.WriteTo(query, dst); err != nil {
		sendErr(ctx, errs, err)
		return
	}

	buf := make([]byte, 9000)
	for {
		if ctx.Err() != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(250 * time.Millisecond))

		n, _, err := conn.ReadFrom(buf)
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			sendErr(ctx, errs, err)
			return
		}
		msg, err := parseMessage(buf[:n])
		if err != nil {
			continue
		}
		sendMessage(ctx, messages, msg)
	}
}

func (b Browser) browseMulticast(ctx context.Context, serviceTypes []string, messages chan<- message, errs chan<- error) {
	group, err := net.ResolveUDPAddr("udp4", multicastAddr)
	if err != nil {
		sendErr(ctx, errs, err)
		return
	}

	conns, err := listenMulticast(group)
	if err != nil {
		sendErr(ctx, errs, err)
		return
	}
	defer func() {
		for _, conn := range conns {
			_ = conn.Close()
		}
	}()

	query, err := buildPTRQuery(serviceTypes, false)
	if err != nil {
		sendErr(ctx, errs, err)
		return
	}
	for _, conn := range conns {
		_, _ = conn.WriteToUDP(query, group)
	}

	var wg sync.WaitGroup
	for _, conn := range conns {
		wg.Add(1)
		go func(conn *net.UDPConn) {
			defer wg.Done()
			readLoop(ctx, conn, messages, errs)
		}(conn)
	}
	wg.Wait()
}

func listenMulticast(group *net.UDPAddr) ([]*net.UDPConn, error) {
	var conns []*net.UDPConn
	ifaces, err := net.Interfaces()
	if err == nil {
		for i := range ifaces {
			iface := ifaces[i]
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagMulticast == 0 {
				continue
			}
			conn, err := net.ListenMulticastUDP("udp4", &iface, group)
			if err != nil {
				continue
			}
			_ = conn.SetReadBuffer(9000)
			conns = append(conns, conn)
		}
	}
	if len(conns) > 0 {
		return conns, nil
	}

	conn, err := net.ListenMulticastUDP("udp4", nil, group)
	if err != nil {
		return nil, err
	}
	_ = conn.SetReadBuffer(9000)
	return []*net.UDPConn{conn}, nil
}

func readLoop(ctx context.Context, conn *net.UDPConn, messages chan<- message, errs chan<- error) {
	buf := make([]byte, 9000)
	for {
		if ctx.Err() != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			sendErr(ctx, errs, err)
			return
		}
		msg, err := parseMessage(buf[:n])
		if err != nil {
			continue
		}
		sendMessage(ctx, messages, msg)
	}
}

func sendMessage(ctx context.Context, messages chan<- message, msg message) {
	select {
	case messages <- msg:
	case <-ctx.Done():
	}
}

func sendErr(ctx context.Context, errs chan<- error, err error) {
	select {
	case errs <- err:
	case <-ctx.Done():
	}
}

type browseState struct {
	serviceTypes map[string]string
	instances    map[string]*serviceBuilder
	hostAddrs    map[string][]net.IP
}

type serviceBuilder struct {
	data Service
}

func newBrowseState(serviceTypes []string) *browseState {
	m := make(map[string]string, len(serviceTypes))
	for _, serviceType := range serviceTypes {
		fqdn := normalizeServiceType(serviceType)
		m[canonicalName(fqdn)] = trimDot(fqdn)
	}
	return &browseState{
		serviceTypes: m,
		instances:    make(map[string]*serviceBuilder),
		hostAddrs:    make(map[string][]net.IP),
	}
}

func (s *browseState) addMessage(msg message) {
	for _, rr := range msg.records {
		switch rr.Type {
		case typePTR:
			serviceName := canonicalName(rr.Name)
			if _, ok := s.serviceTypes[serviceName]; !ok {
				continue
			}
			instance := trimDot(rr.PTR)
			builder := s.builder(instance)
			builder.data.Instance = instance
			builder.data.Service = trimDot(rr.Name)
		case typeSRV:
			builder := s.builder(trimDot(rr.Name))
			builder.data.Instance = trimDot(rr.Name)
			builder.data.Host = trimDot(rr.SRV.Target)
			builder.data.Port = int(rr.SRV.Port)
			builder.data.Priority = int(rr.SRV.Priority)
			builder.data.Weight = int(rr.SRV.Weight)
			if builder.data.Service == "" {
				builder.data.Service = inferServiceType(builder.data.Instance, s.serviceTypes)
			}
		case typeTXT:
			builder := s.builder(trimDot(rr.Name))
			builder.data.Instance = trimDot(rr.Name)
			builder.data.Text = rr.TXT
			builder.data.TXT = txtMap(rr.TXT)
			if builder.data.Service == "" {
				builder.data.Service = inferServiceType(builder.data.Instance, s.serviceTypes)
			}
		case typeA, typeAAAA:
			if rr.IP == nil {
				continue
			}
			host := canonicalName(rr.Name)
			if !ipExists(s.hostAddrs[host], rr.IP) {
				s.hostAddrs[host] = append(s.hostAddrs[host], rr.IP)
			}
		}
	}
}

func (s *browseState) builder(instance string) *serviceBuilder {
	key := canonicalName(instance)
	builder, ok := s.instances[key]
	if !ok {
		builder = &serviceBuilder{
			data: Service{
				Instance: instance,
				TXT:      map[string]string{},
			},
		}
		s.instances[key] = builder
	}
	return builder
}

func (s *browseState) services() []Service {
	out := make([]Service, 0, len(s.instances))
	for _, builder := range s.instances {
		svc := builder.data
		// A multicast DNS response often includes additional records for other
		// services on the same host. Only return records for service types this
		// browser explicitly queried.
		if _, ok := s.serviceTypes[canonicalName(svc.Service)]; !ok {
			continue
		}
		if svc.Host != "" {
			svc.Addrs = append([]net.IP(nil), s.hostAddrs[canonicalName(svc.Host)]...)
		}
		sort.Slice(svc.Addrs, func(i, j int) bool {
			return svc.Addrs[i].String() < svc.Addrs[j].String()
		})
		out = append(out, svc)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Service != out[j].Service {
			return out[i].Service < out[j].Service
		}
		return out[i].Instance < out[j].Instance
	})
	return out
}

func txtMap(items []string) map[string]string {
	out := make(map[string]string, len(items))
	for _, item := range items {
		key, value, ok := strings.Cut(item, "=")
		if !ok {
			out[item] = ""
			continue
		}
		out[key] = value
	}
	return out
}

func ipExists(items []net.IP, ip net.IP) bool {
	for _, item := range items {
		if item.Equal(ip) {
			return true
		}
	}
	return false
}

func inferServiceType(instance string, serviceTypes map[string]string) string {
	canon := canonicalName(instance)
	for serviceType, display := range serviceTypes {
		if strings.HasSuffix(canon, "."+serviceType) || canon == serviceType {
			return display
		}
	}
	return ""
}

func normalizeServiceType(serviceType string) string {
	serviceType = strings.TrimSpace(serviceType)
	serviceType = strings.TrimSuffix(serviceType, ".")
	if !strings.HasSuffix(serviceType, ".local") {
		serviceType += ".local"
	}
	return serviceType + "."
}

func canonicalName(name string) string {
	return strings.ToLower(trimDot(name))
}

func trimDot(name string) string {
	return strings.TrimSuffix(name, ".")
}
