# Architecture

```
 SIP trunks ──UDP/TCP/TLS, RTP/SRTP──┐
 SIP softphones ─────────────────────┤        ┌── REST ──────── your systems
 Web phones ──WSS, DTLS-SRTP─────────┤  PBX   ├── events, webhooks
                                     │  (Go)  └── call audio ── your apps (AI, ...)
                                     └────────┘
```

One process handles signalling, audio and the API, so a call's state lives in
one place.

## Building blocks

| Part | Library | Why |
| --- | --- | --- |
| SIP | [sipgo](https://github.com/emiago/sipgo) (BSD-2) | small, fast, exposes raw messages |
| WebRTC, RTP, SRTP, SDP | [Pion](https://pion.ly) (MIT) | the established Go implementation |
| WebSocket | coder/websocket | small and maintained |

Go gives one static binary, cheap concurrency and a codebase that new
contributors can read.

## Design decisions

- **Back-to-back user agent.** The PBX terminates every leg. That costs CPU
  compared with a proxy, and allows recording, music, application audio,
  statistics and transfer.
- **One internal audio format** (8 kHz PCM, 20 ms). Simple to work with, and
  G.711 converts without audible loss. Wideband codecs would need this changed.
- **Destinations are strings** such as `queue:support`. Routes, fallbacks and
  transfers share one dispatcher.
- **Storage behind an interface** (`store.Store`).

## Scaling

**Today: one server.** Registrations, live calls and traces are in memory;
objects are in a JSON file; call records are appended to a file. One node has
been load tested on one machine; the numbers and limits are in
[Performance](performance.md).

The path to larger installations, not yet built:

1. **PostgreSQL** backend for `store.Store` and call records. Every change to
   the objects still rewrites the whole file.
2. **Shared registration and presence** (for example Redis), so any node can
   reach any phone.
3. **A SIP load balancer** (Kamailio or OpenSIPS) in front of several nodes,
   keeping each dialog on one node.
4. **Metrics and tracing** (Prometheus, OpenTelemetry) and rolling upgrades that
   drain calls.

A node failure ends the calls on it. Keeping calls alive across a failure is not
planned.
