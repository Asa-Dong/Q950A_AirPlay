# Q950A AirPlay Output

Q950A AirPlay Output is a desktop-user service plus a GNOME Quick Settings
extension. It routes Linux desktop audio to a Samsung Q950A soundbar over the
AirPlay 2 path implemented in this repository.

Chinese documentation: [README.zh-CN.md](README.zh-CN.md)

## Components

- Go user service: owns the virtual audio sink, AirPlay session, RTP streaming,
  and DBus control API.
- GNOME extension: provides Quick Settings controls for connect, disconnect,
  target scan, target selection, and render delay.
- User systemd unit: starts the control service at login without connecting
  until the extension or DBus asks it to connect.

## Install

Prerequisites: Go, `pactl`, `setcap`, `systemctl --user`, and GNOME Shell
extension tooling.

```bash
./scripts/install.sh
```

The installer builds the service, installs it to `~/.local/bin`, grants
`cap_net_bind_service` for PTP UDP ports 319/320, installs the GNOME extension,
and enables the user service.

## Uninstall

```bash
./scripts/uninstall.sh
```

The uninstaller stops and disables the user service, disables the GNOME
extension, and removes installed files. Logs under
`~/.local/state/q950a-airplay-output` are left in place.

## Usage

After install, open GNOME Quick Settings and use `Q950A AirPlay`.

- `Connect` creates the virtual output, switches the system output to
  `airplay_q950a`, and starts AirPlay streaming.
- `Disconnect` stops streaming and restores the previous system output.

## Audio Architecture & Pipeline

### 1. Audio Data Flow Diagram

```mermaid
graph TD
    subgraph Linux_Audio ["1. Linux Audio Capture"]
        App["Desktop Apps"] -->|"Mixed Audio Stream"| AudioServer["PipeWire / PulseAudio"]
        AudioServer -->|"pactl load-module"| PipeSink["airplay_q950a Virtual Sink (module-pipe-sink)"]
        PipeSink -->|"Write S16LE 44.1kHz Stereo PCM"| FIFO["/tmp/airplay_q950a.pcm FIFO Pipe"]
    end

    subgraph Go_Service ["2. Processing & Encoding"]
        FIFO -->|"fifoReader non-blocking read"| Capture["Audio Capture Module"]
        Capture -->|"352 samples/pkt PCM framing"| Encoder["ALACEscapeEncoder (ALAC Escape Encoding)"]
        Encoder -->|"ChaCha20-Poly1305 Encryption"| Encryptor["RTP Packetization"]
        PTP["PTP Master / NTP Clock"] -->|"Send Sync Packets"| Encryptor
    end

    subgraph Network_Output ["3. Network Transport"]
        Encryptor -->|"UDP RTP Packets / 7.98ms Pacing"| Network(("Local UDP Network"))
        Network -->|"Encrypted ALAC + PTP Sync"| Soundbar["Samsung Q950A / AirPlay Receiver"]
    end
```

### 2. Pipeline Breakdown

1. **Audio Capture Layer**
   - **Virtual Sink Creation**: The Go service creates a capture-only virtual output (`airplay_q950a`) using `pactl load-module module-pipe-sink`. Audio routed to this sink is forwarded only and not played back locally.
   - **PCM Pipe Writing**: Mixed desktop audio (fixed 44.1 kHz, 16-bit stereo PCM) is continuously written to the FIFO named pipe `/tmp/airplay_q950a.pcm`.
   - **Fallback Capture**: If FIFO creation fails, the service falls back to recording from `airplay_q950a.monitor` via `parec` or `pw-cat`.

2. **Processing & Encoding Layer**
   - **Non-blocking FIFO Reader**: `fifoReader` reads the pipe in non-blocking mode, auto-filling silence buffers when idle to maintain RTP stream timing via `packetPacer`.
   - **ALAC Escape Encoding**: Uses `ALACEscapeEncoder` to wrap raw PCM into uncompressed ALAC escape frames, eliminating complex CPU compression overhead while keeping latency ultra-low.
   - **AirPlay 2 Security & RTP**: Encrypts frames with `ChaCha20-Poly1305` using the session Shared Key (`SHK`), prepending standard 12-byte RTP headers.
   - **Precision Timing**: Built-in PTP (IEEE 1588) Master and NTP timing services periodically send audio sync packets over UDP for clock alignment and render delay control.

3. **Volume Control Pipeline**

```mermaid
graph LR
    User["User Adjusts System Volume"] -->|"pactl set-sink-volume"| SinkVol["airplay_q950a Sink Volume"]
    SinkVol -->|"trackSystemVolume"| Limit["MaxVolumePercent Limiter"]
    Limit -->|"Effective Vol = System Vol × MaxVol / 100"| DB["Convert to AirPlay dB"]
    DB -->|"RTSP SET_PARAMETER volume"| Receiver["Q950A Receiver Volume"]
```


   - **System Volume Sync**: Tracks system volume changes and maps them directly to the receiver.
   - **Safety Limiter**: Effective receiver volume is clamped to `System Volume × MaxVolumePercent / 100` (`MaxVolumePercent` defaults to 50% for speaker protection).
   - **dB Conversion**: Converts calculated volume percentage to decibels (dB) and syncs to Q950A via RTSP.


Service commands:

```bash
systemctl --user status q950a-airplay-output
journalctl --user -u q950a-airplay-output -f
```

Development commands:

```bash
go test ./...
go build -o /tmp/q950a-airplay-output ./cmd/q950a-airplay-output
go run ./cmd/q950a-airplay-output scan
go run ./cmd/q950a-airplay-output ensure-sink
```

## Installed Paths

```text
~/.local/bin/q950a-airplay-output
~/.config/systemd/user/q950a-airplay-output.service
~/.local/share/gnome-shell/extensions/q950a-airplay-output@local/
~/.local/state/q950a-airplay-output/app.log
```

## Notes

The audio backend creates a PulseAudio-compatible `module-pipe-sink` named
`airplay_q950a`. PipeWire/Pulse writes that virtual output to
`/tmp/airplay_q950a.pcm`, and the service streams the FIFO audio as encrypted
ALAC RTP to the Q950A.

More protocol details are in [docs/protocol-notes.md](docs/protocol-notes.md).
Troubleshooting notes are in [docs/troubleshooting.md](docs/troubleshooting.md).
