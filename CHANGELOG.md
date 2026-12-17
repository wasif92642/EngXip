# Changelog

## 0.1.0 (unreleased)

First version: SIP trunks, extensions, web phone, queues, voicemail, hold, blind
transfer, REST API, events, webhooks, application audio streams, call
debugging.

Ring groups, IVR menus, opening hours, conferences, call recording, forwarding,
do not disturb, star codes, call parking, pickup, attended transfer, caller
blocking and uploadable prompts, hold music and greetings.

Per-extension `forward_external`, off by default, to forward incoming calls to
outside numbers.

Capacity and speed, measured and documented in `docs/performance.md`: a load
generator (`test/load`) and an off-by-default `-pprof` flag; much cheaper call
setup, inbound route matching, queue waiting and audio relay.

Lower audio delay under load, and an application's reply starts playing at once.
The Gemini example connects to the model while the call is answered, and
`GEMINI_SILENCE_MS` shortens its wait for the end of the caller's turn.

A slow webhook no longer loses events silently: up to 10,000 wait, drops are
logged, and so are refused requests. Recording costs less memory and adds much
less audio delay under load.
