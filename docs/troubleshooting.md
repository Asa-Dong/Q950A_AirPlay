# Troubleshooting

## Virtual Output Does Not Appear

Run:

```bash
go run ./cmd/q950a-airplay-output ensure-sink
pactl list short sinks
pactl list short sources
```

Expected entries:

```text
airplay_q950a
```

The app also creates `/tmp/airplay_q950a.pcm`, a FIFO used by
`module-pipe-sink`.

Do not run the app with `sudo`; it must run in the desktop user's audio session.

## PTP Bind Fails

Grant the binary permission to bind UDP ports 319 and 320:

```bash
sudo setcap cap_net_bind_service=+ep ~/.local/bin/q950a-airplay-output
```

## Receiver Resolves But Stays Silent

Check the log for these milestones:

```text
RECORD accepted
SETPEERS accepted
SETUP stream accepted
PTP master started
starting encrypted ALAC RTP
```

If PTP starts but the soundbar remains silent, verify the log shows nonzero PTP
delay request/response counters while streaming.

## GNOME Shows The Microphone Icon

The default backend should not create a `q950a-airplay-output` source-output. If
GNOME still shows the microphone indicator, check whether GNOME Settings itself
is showing level meters or whether an older app process is still running:

```bash
pactl list short source-outputs
```

## Rebuild Broke PTP

Running `go build` and replacing the installed binary drops file capabilities.
Re-run the installer or re-apply:

```bash
./scripts/install.sh
sudo setcap cap_net_bind_service=+ep ~/.local/bin/q950a-airplay-output
```
