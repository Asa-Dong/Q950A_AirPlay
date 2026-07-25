package app

type State string

const (
	StateDisconnected State = "disconnected"
	StateConnecting   State = "connecting"
	StateStreaming    State = "streaming"
	StateError        State = "error"
)

type Status struct {
	State        State
	Target       string
	Sink         string
	Error        string
	Packets      uint64
	Frames       uint64
	Bytes        uint64
	MaxAbs       uint16
	LastMaxAbs   uint16
	VolumePct    int
	MaxVolumePct int
	VolumeDB     float64
	LatencyMS    int
}
