# Protocol Notes

The streaming path follows the Q950A-specific AirPlay 2 ordering from the
working prototype:

```text
mDNS resolve _airplay._tcp
RTSP OPTIONS
PAIR-VERIFY preflight M1/M2
PAIR-SETUP transient M1/M2
PAIR-SETUP transient M3/M4
enable encrypted RTSP control
GET /info with txtAirPlay qualifier
SETUP session
start PTP master on UDP 319/320
open events TCP connection
RECORD
SETPEERS /peer-list-changed
SETUP stream
FLUSH
SET_PARAMETER volume
encrypted ALAC RTP
```

Important details:

- `/auth-setup` is skipped by default.
- `SETPEERS /peer-list-changed` is sent before stream `SETUP`.
- PTP uses an Apple-style clock identity: local MAC bytes followed by `0008`.
- RTP payload type defaults to `96`, SSRC is `0`, and ALAC packets use 352 PCM
  frames by default.
- The sender acts as PTP master and must bind UDP `319` and `320`.
