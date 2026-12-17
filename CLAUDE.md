# CLAUDE.md

Guidance for Claude Code (and any other assistant or new contributor) working
in this repository.

## What this is

Engxip is an open-source (Apache-2.0) SIP PBX for Ubuntu, written in Go. It
connects SIP trunks and browser or software SIP phones, and exposes everything
through a REST API, events and per-call audio WebSockets.

## Scope rules

These are product decisions. Do not change them in a pull request without an
issue that agrees to it first.

- **No AI inside the PBX.** AI products are separate applications that use the
  public API, like `examples/gemini-agent`. `internal/` must not import or call
  any AI service.
- **SIP only.** Trunks and SIP/WebRTC phones. No analog or ISDN hardware.
- **No provider-specific code.** A difference between SIP providers becomes a
  field on `store.Trunk` that works for anyone.
- **Pure Go, no cgo.** The result stays a single static binary.
- **Debuggability is a feature.** A new failure path must say what happened in
  the call's events, in words an operator can act on.

## Commands

Run on Linux or WSL with Go 1.27.5 or newer and make.

```bash
make check          # gofmt, vet, all tests: run before every pull request
make test           # tests only
make build          # bin/engxip
bash scripts/dev.sh # run locally: http://localhost:8080, SIP on 5070
bash scripts/seed-dev.sh   # test extensions 1001 and 1002 (dev server only)
go test -run TestQueue -v ./test/e2e   # one scenario
```

## Layout

| Path | What lives there |
| --- | --- |
| `cmd/engxip` | program entry and wiring |
| `internal/pbx` | call engine: SIP handlers, routing, dialling; `handling.go` (menus, groups, star codes), `sharing.go` (parking, pickup, transfer, conferences), `recording.go` |
| `internal/media` | audio: G.711, RTP/SRTP, WebRTC, SDP, DTMF, WAV |
| `internal/store` | PBX objects, validation, file backend |
| `internal/api` | REST, event WebSocket, media WebSocket |
| `internal/trace` | raw SIP capture, ladder, failure hints |
| `internal/events`, `internal/config` | event bus and webhooks; YAML settings |
| `web/static` | browser softphone and console, plain JavaScript, no build step |
| `test/e2e` | simulated phones and providers over real SIP and RTP |
| `api/openapi.yaml` | REST contract |

Start reading at `internal/pbx/signaling.go` (`onInvite`) and
`internal/pbx/features.go` (`run`). `docs/architecture.md` explains the design.

## How a call works

`onInvite` identifies the caller (trunk by IP, otherwise extension by digest),
builds its audio leg, and `resolve` turns the dialled number into a destination
string: `ext:`, `trunk:`, `queue:`, `voicemail:`, `mailbox:` or `app:`. `run`
dispatches it. Each handler returns the next destination (fallback or transfer)
and the party that stays on the call.

A `party` is one SIP dialog plus one `media.Leg`. The PBX is a back-to-back user
agent: every leg ends here, so it can record, inject and measure audio.

Inside the PBX audio is always 20 ms frames of 16-bit PCM at 8 kHz.

## Security invariants

Breaking one of these is a serious bug. Keep the tests that guard them.

1. A call from a trunk can never reach an outbound trunk, except through the
   forwarding of an extension an administrator gave `forward_external` (off by
   default, never settable from a phone). `resolve` only offers
   outbound routes to authenticated extensions with `allow_outbound`, and
   `store.ValidDestination` rejects `trunk:` in routes and fallbacks.
2. Anyone who is not a known trunk address must pass digest authentication.
3. In-dialog requests (BYE, re-INVITE, REFER, INFO) must match the dialog tags.
4. The API never returns passwords or HA1 hashes, and traces redact digest
   responses and SRTP keys.
5. Applications attached to a call may transfer only to internal numbers.

## Conventions

- `gofmt`; errors are wrapped with context; `log/slog` for logging.
- Exported names and non-obvious decisions get a comment that says *why*.
- Every change in behaviour comes with a test. Call flows belong in `test/e2e`.
- Update `docs/` and `api/openapi.yaml` in the same pull request.
- Add a dependency only when the standard library cannot reasonably do the job.

## Traps already hit

- Browsers send `c=IN IP4 0.0.0.0` in SDP. It does not mean "on hold" for
  WebRTC (see `onHold`).
- Pion answers a hold offer with `sendrecv`; `mirrorDirection` corrects it.
- `sip.SIPDebugTracer` is global: tests that run phones and the PBX in one
  process record both sides.
- Requests sent from the SIP listening port need the listener registered first
  (see the wait in `Start`).
