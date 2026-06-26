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

func Resolve(ctx context.Context, opts DiscoveryOptions) (Device, error) {
	if opts.Host != "" && opts.Port != 0 {
		return Device{Name: opts.Name, Host: opts.Host, Port: opts.Port}, nil
	}
	services, err := Scan(ctx, opts.Timeout, opts.Mode)
	if err != nil {
		return Device{}, err
	}
	name := strings.ToLower(opts.Name)
	var fallback *mdns.Service
	for i := range services {
		svc := services[i]
		matchesName := name == "" ||
			strings.Contains(strings.ToLower(svc.Instance), name) ||
			strings.Contains(strings.ToLower(svc.Host), name)
		if isRAOP(svc) && fallback == nil && matchesName {
			fallback = &services[i]
		}
		if !isAirPlay(svc) || !matchesName {
			continue
		}
		if device, ok := serviceToDevice(svc); ok {
			return device, nil
		}
	}
	if fallback != nil {
		if device, ok := serviceToDevice(*fallback); ok {
			return device, nil
		}
	}
	return Device{}, fmt.Errorf("airplay: no resolved _airplay._tcp service found for %q", opts.Name)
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
