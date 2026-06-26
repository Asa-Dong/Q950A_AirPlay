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
- System volume controls the virtual sink and defaults to 20%.
- AirPlay receiver volume is kept at 0 dB to avoid double attenuation.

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
