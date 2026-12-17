# Roadmap

Ordered by what blocks production use. Pick anything and open an issue.

## Before production

- [ ] Interoperability tests with real providers and popular softphones
- [x] Load test one node and publish the numbers ([Performance](performance.md))
- [x] Load test browser (WebRTC) and SRTP calls ([Performance](performance.md))
- [ ] Load test on server hardware, over a real network
- [ ] RTCP, and ending calls whose audio has stopped
- [ ] PostgreSQL backend for objects and call records
- [ ] API roles and several keys; HTTPS by default
- [ ] Security review

## PBX features

- [ ] Voicemail to email; built-in spoken prompts
- [ ] BLF, presence and message-waiting indication
- [ ] Paging, follow-me, queue announcements and agent login
- [ ] Attended transfer and feature buttons in the web phone
- [ ] Listen in on a live call through the audio API

## Protocols

- [ ] Opus and G.722
- [ ] STUN and TURN settings for web phones
- [ ] IPv6
- [ ] 100rel and session timers

## Scale

- [ ] Shared registrations, several nodes behind a SIP load balancer
- [ ] Prometheus metrics and OpenTelemetry traces
- [ ] Draining for upgrades without dropping calls
