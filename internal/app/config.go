package app

import "time"

const (
	DefaultTargetName      = "Samsung"
	DefaultSinkName        = "airplay_q950a"
	DefaultSinkDescription = "Samsung Q950A AirPlay"
	DefaultSampleRate      = 44100
	DefaultChannels        = 2
	DefaultFramesPerPacket = 352
	DefaultVolumePercent   = 20
	DefaultMaxVolumePercent = 50
	DefaultRenderDelay     = 2 * time.Second
	DefaultSinkLatency     = 1 * time.Second
)

type Config struct {
	TargetName      string
	Host            string
	Port            int
	SinkName        string
	SinkDescription string
	AutoDefault     bool
	AutoConnect     bool
	SampleRate      int
	Channels        int
	FramesPerPacket int
	VolumePercent   int
	MaxVolumePercent int
	AuthSetup       bool
	RenderDelay     time.Duration
	SinkLatency     time.Duration
	DiscoveryTime   time.Duration
	DiscoveryMode   string
	LogFile         string
}

func DefaultConfig() Config {
	return Config{
		TargetName:      DefaultTargetName,
		SinkName:        DefaultSinkName,
		SinkDescription: DefaultSinkDescription,
		AutoConnect:     true,
		SampleRate:      DefaultSampleRate,
		Channels:        DefaultChannels,
		FramesPerPacket: DefaultFramesPerPacket,
		VolumePercent:   DefaultVolumePercent,
		MaxVolumePercent: DefaultMaxVolumePercent,
		AuthSetup:       false,
		RenderDelay:     DefaultRenderDelay,
		SinkLatency:     DefaultSinkLatency,
		DiscoveryTime:   3 * time.Second,
		DiscoveryMode:   "auto",
	}
}

func (c Config) withDefaults() Config {
	d := DefaultConfig()
	if c.TargetName == "" {
		c.TargetName = d.TargetName
	}
	if c.SinkName == "" {
		c.SinkName = d.SinkName
	}
	if c.SinkDescription == "" {
		c.SinkDescription = d.SinkDescription
	}
	if c.SampleRate == 0 {
		c.SampleRate = d.SampleRate
	}
	if c.Channels == 0 {
		c.Channels = d.Channels
	}
	if c.FramesPerPacket == 0 {
		c.FramesPerPacket = d.FramesPerPacket
	}
	if c.VolumePercent == 0 {
		c.VolumePercent = d.VolumePercent
	}
	if c.MaxVolumePercent == 0 {
		c.MaxVolumePercent = d.MaxVolumePercent
	}
	if c.RenderDelay == 0 {
		c.RenderDelay = d.RenderDelay
	}
	if c.SinkLatency == 0 {
		c.SinkLatency = d.SinkLatency
	}
	if c.DiscoveryTime == 0 {
		c.DiscoveryTime = d.DiscoveryTime
	}
	if c.DiscoveryMode == "" {
		c.DiscoveryMode = d.DiscoveryMode
	}
	return c
}
