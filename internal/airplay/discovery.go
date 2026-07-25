package airplay

import (
	"context"
	"fmt"
	"strings"
	"time"

	"q950a-airplay-output/internal/airplay/protocol/mdns"
	"q950a-airplay-output/internal/airplay/protocol/raop"
)

type Device = raop.Device

type DiscoveryOptions struct {
	Host    string
	Port    int
	Name    string
	Timeout time.Duration
	Mode    string
}

func Scan(ctx context.Context, timeout time.Duration, mode string) ([]mdns.Service, error) {
	browser := mdns.Browser{Timeout: timeout, Mode: mdns.Mode(mode)}
	return browser.Browse(ctx, "_airplay._tcp.local.", "_raop._tcp.local.")
}

func CleanDeviceName(name string) string {
	name = strings.TrimSpace(name)
	name = strings.TrimSuffix(name, ".")
	suffixes := []string{
		"._airplay._tcp.local",
		"._raop._tcp.local",
		"._airplay._tcp",
		"._raop._tcp",
		".local",
	}
	for _, suffix := range suffixes {
		if strings.HasSuffix(strings.ToLower(name), suffix) {
			name = name[:len(name)-len(suffix)]
			break
		}
	}
	if idx := strings.Index(name, "@"); idx >= 0 {
		name = name[idx+1:]
	}
	return strings.TrimSpace(name)
}

func Resolve(ctx context.Context, opts DiscoveryOptions) (Device, error) {
	if opts.Host != "" && opts.Port != 0 {
		return Device{Name: CleanDeviceName(opts.Name), Host: opts.Host, Port: opts.Port}, nil
	}
	services, err := Scan(ctx, opts.Timeout, opts.Mode)
	if err != nil {
		return Device{}, err
	}
	reqName := strings.TrimSpace(opts.Name)
	reqClean := strings.ToLower(CleanDeviceName(opts.Name))

	var fallback *mdns.Service
	for i := range services {
		svc := services[i]
		svcClean := strings.ToLower(CleanDeviceName(svc.Instance))
		svcRaw := strings.ToLower(svc.Instance)
		svcHost := strings.ToLower(svc.Host)

		matchesName := reqClean == "" ||
			svcClean == reqClean ||
			strings.Contains(svcClean, reqClean) ||
			strings.Contains(reqClean, svcClean) ||
			(reqName != "" && strings.Contains(svcRaw, strings.ToLower(reqName))) ||
			(reqName != "" && strings.Contains(svcHost, strings.ToLower(reqName)))

		if isRAOP(svc) && fallback == nil && matchesName {
			fallback = &services[i]
		}
		if !isAirPlay(svc) || !matchesName {
			continue
		}
		if device, ok := serviceToDevice(svc); ok {
			device.Name = CleanDeviceName(svc.Instance)
			return device, nil
		}
	}
	if fallback != nil {
		if device, ok := serviceToDevice(*fallback); ok {
			device.Name = CleanDeviceName(fallback.Instance)
			return device, nil
		}
	}
	return Device{}, fmt.Errorf("airplay: no resolved service found for %q", opts.Name)
}

func serviceToDevice(svc mdns.Service) (Device, bool) {
	host := svc.Host
	if len(svc.Addrs) > 0 {
		host = svc.Addrs[0].String()
	}
	if host == "" || svc.Port == 0 {
		return Device{}, false
	}
	return Device{
		Name: svc.Instance,
		Host: host,
		Port: svc.Port,
		TXT:  svc.TXT,
	}, true
}

func isAirPlay(svc mdns.Service) bool {
	service := strings.ToLower(svc.Service)
	instance := strings.ToLower(svc.Instance)
	return strings.Contains(service, "_airplay._tcp") || strings.Contains(instance, "._airplay._tcp")
}

func isRAOP(svc mdns.Service) bool {
	service := strings.ToLower(svc.Service)
	instance := strings.ToLower(svc.Instance)
	return strings.Contains(service, "_raop._tcp") || strings.Contains(instance, "._raop._tcp")
}
