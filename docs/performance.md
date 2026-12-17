# Performance

Measured on 16-17 December 2026 on one machine, over loopback. These are the
numbers of that setup, not a promise for yours.

## Summary

On a laptop-class CPU (12 virtual CPUs under WSL2), with the load generator on
the same machine:

| What | Measured |
| --- | --- |
| Concurrent calls with two-way audio | 3,000 held, no audio packet lost, 5.6 CPUs (3,500 also lost none, with the machine 91% busy) |
| The same with the PBX limited to 4 CPUs | 2,500 held, no audio packet lost, 3.6 CPUs |
| New calls per second (each lasting 1 s) | 800 with call setup p99 40 ms; 1,200 all answered, p99 109 ms |
| The same with the PBX limited to 4 CPUs | 400 with p99 31 ms; 800 all answered, p99 129 ms |
| Registrations | 2,000 phones in 0.2 s |
| Encrypted (SRTP) calls held | 2,000, no audio lost |
| Browser (WebRTC) calls held | 500 with delay p99 9 ms; 1,000 with 53 ms |
| Calls held while recording every one | 2,000, no audio lost |

None of these is where the PBX failed. They are the highest steps that were run
or that the machine could still generate traffic for. A
[comparison with Asterisk](#compared-with-asterisk) on the same machine follows.

**Check two settings before expecting numbers like these:**

- **`media.port_min` / `media.port_max`.** Every plain RTP leg takes one even
  port. The default range 20000-30000 holds 5,000 legs, so **2,500 calls**. The
  tests used 12000-32000.
- **`net.core.rmem_max`.** See [the SIP receive buffer](#sip-receive-buffer).

## Test setup

| | |
| --- | --- |
| CPU | Intel Core i5-12450HX, 12 virtual CPUs in WSL2 |
| Memory | 11 GiB |
| System | Ubuntu 26.04.1, kernel 6.6.87.2-microsoft-standard-WSL2, `rmem_max` 212992 |
| Go | 1.27.5 |
| PBX configuration | 2,000 registered extensions, 2,000 inbound number routes, 1 trunk, 1 outbound route |
| Call mix | a third each: trunk to extension, extension to trunk, extension to extension |
| Audio | G.711 µ-law, 20 ms packets, sent continuously in both directions, no SRTP unless a section says so |

The generator ([test/load](../test/load)) starts the PBX as its own process and
plays the provider (127.0.0.2) and the phones (127.0.0.1) with real SIP, digest
authentication and RTP. Every RTP packet carries the time it was sent, so loss
and delay are measured from one end of a call to the other, through the PBX.

- **CPU** is the PBX process only, in cores (1.00 = one CPU fully used), from
  `/proc`. **Memory** is its resident size.
- **Setup** is from sending INVITE to the answer. Called phones answer at once,
  so this is the PBX's own delay.
- **Held calls** are added at 40 per second, then measured for 20 s. A level
  includes the calls of the levels before it.
- **Call rate** starts calls at a steady rate for 20 s and hangs each up after
  1 s. Audio loss is not reported there: calls end while audio is in flight.
- The generator uses 2 to 4.5 cores itself. Above about 3,000 held calls it
  cannot keep its own send times and the delays stop meaning much (its own p99
  lateness was 29 ms at 3,500).
- Each figure is one run. Points that were repeated differed by about 10% in CPU;
  the number of dropped datagrams differed far more.

"Before" is version 0.1 as it was when testing started. "After" is the same code
plus only the changes listed under [What was changed](#what-was-changed), so
nothing else differs. The tree with the features added meanwhile was then
checked at two points (1,000 held calls: 3.5 cores; 400 calls/s: 2.5 cores).

## Results: held calls

PBX free to use all 12 CPUs. No audio packet was lost at any level, before or
after.

| Calls | CPU cores before → after | Setup p50 ms | Setup p99 ms | Audio delay p99 ms | Memory MiB after |
| --- | --- | --- | --- | --- | --- |
| 500 | 2.83 → 2.49 | 27 → 5 | 70 → 28 | 11 → 3 | 102 |
| 1,000 | 3.71 → 3.33 | 29 → 4 | 62 → 15 | 14 → 4 | 142 |
| 1,500 | 4.40 → 4.03 | 28 → 4 | 54 → 13 | 20 → 9 | 190 |
| 2,000 | 5.06 → 4.32 | 36 → 4 | 82 → 19 | 43 → 16 | 242 |
| 2,500 | 5.81 → 4.75 | 54 → 4 | 186 → 39 | 45 → 25 | 289 |
| 3,000 | 6.69 → 5.58 | 100 → 4 | 411 → 51 | 85 → 38 | 339 |
| 3,500 | 7.08 → 6.29 | 354 → 8 | 2035 → 87 | 258 → 62 | 388 |

PBX pinned to 4 CPUs (`-pbx-cpus 0-3`):

| Calls | CPU cores before → after | Setup p99 ms |
| --- | --- | --- |
| 250 | 1.19 → 0.99 | 95 → 25 |
| 500 | 1.80 → 1.64 | 53 → 9 |
| 1,000 | 2.33 → 2.13 | 49 → 21 |
| 1,500 | 2.73 → 2.43 | 128 → 30 |
| 2,000 | 3.52 → 2.89 | 357 → 48 |
| 2,500 | 3.83 → 3.57 | 1106 → 87 |

With 500 calls up and 200 more callers waiting in a queue of 100 busy agents,
CPU went from 3.22 to 2.85 cores and setup p99 from 68 to 21 ms. Waiting callers
received 99.9% of their hold music.

## Results: new calls per second

12 CPUs:

| Calls/s | CPU cores before → after | Setup p50 ms | Setup p99 ms | Answered before | Memory MiB after |
| --- | --- | --- | --- | --- | --- |
| 50 | 2.96 → 1.32 | 25 → 4 | 55 → 8 | all | 101 |
| 100 | 4.93 → 1.70 | 26 → 4 | 79 → 8 | all | 150 |
| 200 | 10.25 → 2.13 | 191 → 3 | 829 → 7 | all, machine 93% busy | 231 |
| 400 | 10.36 → 2.54 | 10720 → 2 | 28524 → 11 | 6,739 of 8,000 | 437 |
| 800 | not run → 3.44 | 2 | 40 | | 814 |
| 1,200 | not run → 4.67 | 2 | 109 | | 1360 |

After the changes every call was answered at every rate.

4 CPUs:

| Calls/s | CPU cores before → after | Setup p99 ms before → after | Answered before |
| --- | --- | --- | --- |
| 50 | 2.07 → 0.68 | 63 → 7 | all |
| 100 | 3.21 → 0.97 | 65 → 8 | all |
| 200 | 3.94 → 1.41 | 22974 → 9 | 3,757 of 4,000 |
| 400 | 3.93 → 1.83 | 29816 → 31 | 3,233 of 8,000 |
| 800 | not run → 2.68 | 129 | |

## What was changed

Each was chosen from a CPU, allocation or lock profile of the running PBX.

| Found | Share of PBX CPU before | Change |
| --- | --- | --- |
| Every read of the store decoded the whole JSON document, several times per call, and most garbage collection came from it | about half while setting up calls, before counting collection | decoded once per change; `Snapshot()` returns that shared, read-only value |
| A queue asked "is this agent busy?" by looking at every dialog, for every member, every second, for every caller | 36% with 200 callers waiting | dialogs are indexed by extension |
| Matching an inbound number sorted all route names | 9% at 400 calls/s | one pass, no sorting |
| Finding the local address to advertise opened a socket each time (and resolved names) | 8% at 1,200 calls/s | answers kept for 10 s |
| The SIP trace searched and rewrote every message with regular expressions | 6-7% at high call rates | plain header scan; redaction only when there is something to redact |
| Outbound calls counted all live dialogs even without a channel limit | 5% at 1,200 calls/s | counted only for trunks with `max_channels` |
| Each audio packet was copied and allocated several times; G.711 encoding used loops | allocation about 5 GB per 15 s at 1,000 calls; encoding 5.5% | one allocation per received packet, none per sent packet; loop-free encoding |

Also: the PBX now asks for a larger SIP receive buffer.

The tables above were measured before the change described next.

Suspected beforehand and **not** found to matter: one timer per audio stream,
the statistics lock taken for each packet, and the lock that hands out media
ports. Waiting on the PBX's own locks was 0.2% of all lock waiting.

## Audio delay

A later change lowered it. Each packet of a connected call used to be received by
one goroutine and handed to a second one to send; now the receiver sends it
itself (`media.Leg.Pipe`), and nothing is allocated on that path. Delay p99 in
milliseconds, three alternating runs of each build:

| Held calls | Before | After | Asterisk, native bridge |
| --- | --- | --- | --- |
| 500 | 3.3, 3.3, 3.0 | 1.1, 3.0, 1.7 | 2.3, 2.8 |
| 2,000 | 17.5, 16.5, 18.5 | 3.6, 2.9, 11.5 | 3.9 |
| 3,000 | 213, 78, 58 | 5.4, 6.5 | not run |

Runs without a valid result are left out (the generator could not keep up).
Delay p50 stayed at about 1 ms; Asterisk's was 0.4 ms. At 2,000 calls the PBX
went from 4.3 cores to between 3.5 and 4.3, and from 248 to about 175 MiB.

Limiting the Go runtime (`GOMAXPROCS=8`) or changing garbage collection (`GOGC`)
gave no dependable gain, so both are left at their defaults.

## AI voice agent

The [Gemini example](../examples/gemini-agent) called against the real Gemini
Live API (`gemini-3.8-live`, 17 December 2026), one call at a time, from the
caller's side. Medians of 9 replies to a short computer-generated question:

| | Inbound number (DID) | Extension dialling it |
| --- | --- | --- |
| Call answered | 17 ms | 18 ms |
| Greeting after the answer | 1.28 s | 1.25 s |
| Reply after the caller stops | 1.30 s | 1.28 s |
| Reply with `GEMINI_SILENCE_MS=500` | 0.94 s | 0.96 s |

Nearly all of this is spent outside the PBX: in the network to Google, in the
model, and in the model waiting to be sure the caller has finished.
`GEMINI_SILENCE_MS` sets that wait. 200 ms gained nothing over 500 and once
answered before the question had ended. A person pauses more than a computer
voice does, so try it on real callers.

Connecting to Gemini while the call is being answered, not after, saved about
50 ms of the greeting. The PBX also starts playing a reply as soon as it arrives
instead of at its next 20 ms tick.

This was not compared with Asterisk, which would need its own connector to the
model. To repeat it, see
[test/e2e/gemini_live_test.go](../test/e2e/gemini_live_test.go).

## What limits it now

**Held calls: the UDP sockets.** Sending and receiving datagrams is the largest
item (36% of CPU at 1,000 calls), followed by the Go runtime waking threads for
thousands of sockets (19%). G.711 conversion is small. Roughly, this machine
spent 1.5 to 2 cores per 1,000 calls.

**Call rate: SIP handling and memory.** The SIP library keeps each transaction
for up to 32 s, as the protocol requires, so memory grows with the call rate:
1.4 GiB at 1,200 calls/s.

### SIP receive buffer

All SIP over UDP arrives on one socket. When the PBX falls behind for a moment,
the kernel drops what does not fit in the socket's buffer, the peer sends it
again about half a second later, and that call is set up late. This started
between 800 and 1,200 calls/s here (0 datagrams dropped at 800 with 12 CPUs, 11
with 4; 156 and 1,979 in two runs at 1,200).

Ubuntu limits the buffer to 212 KB (`net.core.rmem_max`). The PBX asks for
8 MB and gets as much as the limit allows. On a busy server, raise it:

```bash
echo 'net.core.rmem_max=8388608' | sudo tee /etc/sysctl.d/60-engxip.conf
sudo sysctl --system   # then restart Engxip
```

The effect of raising it was **not measured**: the test machine was left at the
default. To see whether datagrams are being dropped, watch `UdpRcvbufErrors` in
`nstat -az UdpRcvbufErrors`.

## Encryption, TCP, TLS and browser calls

Every call in this section was answered, and no audio packet was lost wherever
loss was measured (held calls).

**SRTP** (encrypted audio from the trunk and from the phones that call; phones
being called get plain RTP, as the PBX offers it):

| Held calls | CPU cores: plain / SRTP | Memory MiB | Audio delay p99 ms |
| --- | --- | --- | --- |
| 500 | 1.9 / 2.7 | 89 / 140 | 2.6 / 4.0 |
| 1,000 | 3.1 / 3.4 | 125 / 175 | 3.2 / 5.8 |
| 2,000 | 3.9 / 4.4 | 182 / 290 | 3.1 / 40 (9 in a run with inbound calls only) |

**SIP over TCP and TLS** cost about the same as UDP. All calls were answered at
100, 200, 400 and 800 calls/s:

| Calls/s | Setup p99 ms: UDP / TCP / TLS / TLS with SRTP | CPU cores, same order |
| --- | --- | --- |
| 100 | 9 / 10 / 10 / 10 | 1.5 / 1.5 / 1.5 / 1.6 |
| 400 | 6 / 9 / 10 / 11 | 2.3 / 2.4 / 2.3 / 2.5 |
| 800 | 16 / 11 / 14 / 86 | 3.0 / 3.1 / 3.2 / 3.7 |

The phones shared 4 connections here. Real phones have one each, which costs
more memory; that was not measured. With 100 TLS connections, setup p99 at 800
calls/s was 40 ms.

**Browser phones** (WebRTC with ICE, DTLS and SRTP, SIP over WebSocket; the
trunk side stays plain RTP). A third of the calls have no browser, a third one
and a third two, so 1,000 calls are 1,333 browser legs:

| Held calls | CPU cores | Memory MiB | Audio delay p99 ms | Setup p99 ms |
| --- | --- | --- | --- | --- |
| 100 | 1.7 | 123 | 2 | 99 |
| 250 | 2.4 | 258 | 3 | 43 |
| 500 | 3.6 | 471 | 9 | 38 |
| 1,000 | 5.0 | 911 | 53 | 414 |

A browser leg costs much more than a plain one: about 0.7 MiB of memory and
about 29 goroutines. At 10 to 100 new browser calls per second over secure
WebSocket, all were answered, with setup p99 under 40 ms.

The simulated browser is the Go WebRTC library on the same machine, not a real
browser, and there was no network between it and the PBX.

## Recording, conferences, menus and applications

**Recording** every call, to memory-backed `/tmp`, two runs:

| Held calls | CPU cores | Memory MiB | Audio delay p99 ms | Before the change below |
| --- | --- | --- | --- | --- |
| 500 | 1.9 - 2.2 | 148 - 156 | 2.3 - 2.8 | 3.8 - 7.3 |
| 1,000 | 3.2 - 3.5 | 227 - 247 | 2.9 - 3.1 | 6.1 - 10 |
| 2,000 | 4.0 - 4.3 | 410 | 3.1 - 3.3 | 26 - 31, 525 MiB |

The recorder used to allocate memory for every frame of every call; it now
reuses one buffer and writes every 200 ms. All 2,000 files were complete. On
the WSL virtual disk instead of memory, delay p99 was 2.8 ms at 1,000 calls and
35 ms at 2,000 (one run). A recording takes 115 MB per hour of call, so 2,000
calls write 64 MB every second: size the disk for it.

**Conferences**, rooms of 10 with one person speaking:

| Callers | CPU cores | Memory MiB | Audio delay p99 ms |
| --- | --- | --- | --- |
| 250 | 1.3 - 1.6 | 82 | 22 - 23 |
| 500 | 2.1 - 2.2 | 72 | 24 - 25 |
| 1,000 | 2.8 - 2.9 | 90 | 29 - 31 |

500 callers in rooms of 100 took 2.1 cores. The delay includes the mixer's
20 ms clock.

**Menus:** 500 callers each keyed an extension into a menu and were connected
(2.5 cores, delay p99 3 ms).

**Applications** on the audio WebSocket, each sending the caller's audio
straight back, so the delay is to the application and home again:

| Calls | CPU cores | Audio delay p99 ms |
| --- | --- | --- |
| 100 | 1.8 | 25 |
| 500 | 3.0 | 42 |
| 1,000 | 4.3 | 90 |

The applications ran inside the load generator, which used 3 cores at 1,000.

## API, events and webhooks

500 calls held, while clients read the calls, the registrations, the history and
one extension without pausing, and another changed an extension twice a second:

| API clients | Requests/s | CPU cores | Audio delay p99 ms | Errors |
| --- | --- | --- | --- | --- |
| none | 0 | 2.1 | 2.8 | |
| 4 | 1,400 | 5.5 | 3.9 | 0 |
| 32 | 1,700 | 6.7 | 4.4 | 0 |

Calls were not hurt, but **polling is expensive**: with 500 calls up, one list
of calls is 440 KB and one list of 2,000 registrations 306 KB. Follow the event
stream instead. The event WebSocket and a fast webhook received the start and
end of all 500 calls.

A **slow webhook** (100 ms per request, 200 phones, 300 calls in 15 s) used to
receive 414 of 1,400 events, with nothing in the log. Events now wait in a queue
of 10,000 and it received all 1,400; if the queue overflows, the log says so.
The queue also means a slow receiver gets events late: at 100 ms each, 1,000
events take 100 s.

## A long run

One 30-minute run: 10 new calls a second, each 60 s long (about 600 at any
moment, 18,000 in all), with audio, an event WebSocket and a webhook.

- All 18,000 were answered, setup p99 9 ms, audio delay p99 3 ms.
- Memory was 101 MiB after two minutes and 104 MiB at the end. Goroutines and
  open files stayed flat, and fell to idle (14 and 13) when the calls ended.
- The subscriber and the webhook each received all 74,000 events.

Audio loss is not measured when calls come and go, and API clients did not read
during these 30 minutes. A separate one-minute run with both (20 new calls a
second, about 400 at once, 4 API clients) answered all 1,200 calls with setup
p99 24 ms, audio delay p99 11 ms and 5.0 cores.

## Not measured

- A real network: everything here ran over loopback, with no delay, loss,
  jitter or NAT.
- A bare-metal server. All figures are from WSL2 on a laptop processor.
- Real SIP providers, phones and browsers.
- Runs of hours or days.

## Compared with Asterisk

Same machine, same load generator, same scenarios, one PBX at a time, on
17 December 2026.

**In short, on this machine:** Engxip answered every new call at up to 1,200
calls/s on 12 CPUs and 800 on 4, Asterisk only up to 400. Engxip held more
calls on 4 CPUs and used a third of the memory or less. Up to 1,500 held calls on
12 CPUs it used about the same CPU as Asterisk's native bridge. Asterisk added
less delay to the audio as the call count grew; a change made afterwards closed
most of that gap (see [Audio delay](#audio-delay)). With encrypted, recorded,
conference and browser calls Engxip also used less CPU and memory, and as
installed Asterisk lost audio with 500 encrypted or 500 browser calls (see
[those cases](#encrypted-recorded-conference-and-browser-calls)). This says
nothing about reliability, features or interoperability; for those see the
[comparison](comparison.md).

### What was compared

- **Engxip:** the current code, with the changes above and the features added
  meanwhile. Its figures come from these runs, so they differ a little from the
  tables above (setup p99 at 1,200 calls/s was 189 ms here, 109 ms there).
- **Asterisk 22.5.2** (Ubuntu package), `chan_pjsip`, only the modules these calls
  need, 65,536 file descriptors, otherwise default settings.
  - **native:** as installed, Asterisk forwards RTP between the two phones without
    processing frames (`bridge_native_rtp`).
  - **processing:** that bridge not loaded, so audio goes through Asterisk's
    frame path, which is closer to what Engxip does for every call.
- **Same on both:** 2,000 registered extensions with digest authentication, the
  trunk identified by address, G.711 µ-law with no transcoding between phones,
  audio through the PBX (no direct media), call records on, only warnings and
  errors logged.

### Held calls

No audio packet was lost in any row shown with a number. "n/a" means the load
generator, sharing the machine, could no longer send audio at the full rate (the
machine was 88% busy), so there is no valid figure.

12 CPUs:

| Calls | CPU cores: Engxip / native / processing | Memory MiB | Audio delay p99 ms | Setup p99 ms |
| --- | --- | --- | --- | --- |
| 500 | 2.60 / 2.63 / 3.93 | 102 / 288 / 287 | 3.5 / 2.3 / 2.4 | 21 / 20 / 19 |
| 1,000 | 3.62 / 3.50 / 5.03 | 143 / 432 / 432 | 5.6 / 2.1 / 2.5 | 22 / 17 / 13 |
| 1,500 | 4.15 / 4.08 / 6.21 | 192 / 582 / 580 | 9.6 / 2.4 / 2.6 | 22 / 13 / 15 |
| 2,000 | 4.29 / 4.95 / n/a | 242 / 732 / n/a | 15 / 3.1 / n/a | 17 / 21 / n/a |
| 2,500 | 4.67 / n/a / n/a | 293 / n/a / n/a | 22 / n/a / n/a | 42 / n/a / n/a |
| 3,000 | 5.38 / n/a / n/a | 339 / n/a / n/a | 39 / n/a / n/a | 43 / n/a / n/a |

PBX limited to 4 CPUs (the generator had room, so every row is valid):

| Calls | Engxip: cores, setup p99 | Asterisk native | Asterisk processing |
| --- | --- | --- | --- |
| 250 | 1.01, 22 ms | 1.31, 23 ms | 1.62, 35 ms |
| 500 | 1.61, 16 ms | 1.98, 19 ms | 2.48, 18 ms |
| 1,000 | 2.11, 25 ms | 2.56, 17 ms | 3.01, 18 ms |
| 1,500 | 2.39, 34 ms | 2.99, 65 ms | all 4 used, 18 s |
| 2,000 | 2.91, 53 ms | all 4 used, 12 s | only 92 of 500 new calls answered, 3.5% of audio lost |
| 2,500 | 3.57, 95 ms | only 24 of 500 new calls answered, 2.5% of audio lost | not run |

### New calls per second

Each call lasted 1 s; 20 s at each rate. Figures are calls answered and setup
p99; a call not answered within 30 s counts as failed.

12 CPUs:

| Calls/s | Engxip | Asterisk native | Asterisk processing | CPU cores (same order) | Memory MiB |
| --- | --- | --- | --- | --- | --- |
| 50 | all, 8 ms | all, 13 ms | all, 32 ms | 1.30 / 1.41 / 1.49 | 99 / 273 / 272 |
| 100 | all, 8 ms | all, 11 ms | all, 11 ms | 1.71 / 2.22 / 2.38 | 145 / 463 / 466 |
| 200 | all, 8 ms | all, 7 ms | all, 9 ms | 2.17 / 2.84 / 3.21 | 234 / 799 / 799 |
| 400 | all, 12 ms | all, 20 ms | all, 31 ms | 2.52 / 4.66 / 4.98 | 431 / 1760 / 1475 |
| 800 | all, 60 ms | 96%, 21 s | 94%, 21 s | 3.43 / 6.72 / 7.51 | 792 / 3792 / 3460 |
| 1,200 | all, 189 ms | 70%, 26 s | 80%, 26 s | 4.74 / 6.77 / 7.35 | 1405 / 5136 / 4953 |

4 CPUs:

| Calls/s | Engxip | Asterisk native | Asterisk processing |
| --- | --- | --- | --- |
| 50 | all, 6 ms | all, 12 ms | all, 12 ms |
| 100 | all, 7 ms | all, 12 ms | all, 13 ms |
| 200 | all, 17 ms | all, 8 ms | all, 9 ms |
| 400 | all, 31 ms | all, 92 ms | all, 11 s |
| 800 | all, 108 ms | 74%, 28 s | 65%, 29 s |

Typical (p50) setup below the limits was 2-5 ms for Engxip and 4-12 ms for
Asterisk (18 ms at 400 calls/s on 4 CPUs with the native bridge).

When Asterisk failed, it logged internal work queues backing up, and the kernel
dropped SIP datagrams it had not read in time. One tuning attempt at 800 calls/s
(`taskprocessor_overload_trigger = none` and a PJSIP thread pool of 50 to 200)
did not change the outcome. Someone who tunes Asterisk for a living might do
better; we did no more than that.

### Queue

500 connected calls plus 200 callers waiting for 100 busy agents:

| | Engxip | Asterisk native | Asterisk processing |
| --- | --- | --- | --- |
| CPU cores | 2.87 | 2.76 | 4.00 |
| Memory MiB | 166 | 349 | 348 |
| Setup p99 ms | 18 | 13 | 13 |
| Audio delay p99 ms | 3.2 | 1.6 | 1.9 |
| Hold music received | 99.9% | 99.9% | 99.9% |

Registering 2,000 phones took 0.2 s with Engxip and 0.3 s with Asterisk.

### Encrypted, recorded, conference and browser calls

Measured later the same day. Asterisk had only the settings each case needs
(`media_encryption = sdes` on the trunk, `webrtc = yes` on the phones,
`MixMonitor`, `ConfBridge`). Figures are CPU cores, memory in MiB and audio
delay p99 in ms.

| Case | Calls | Engxip | Asterisk |
| --- | --- | --- | --- |
| Plain, trunk to phone | 500 | 2.3, 79, 3 | 2.5, 286, 2 |
| | 1,000 | 3.3, 115, 3 | 3.6, 433, 2 |
| | 2,000 | 4.0, 156, 3 | 4.9, 731, 4 |
| SRTP from the trunk | 500 | 2.6, 127, 3 | **lost 32% and 43% of audio** (two runs) |
| | 2,000 | 4.2, 271, 9 | not run |
| Recording | 500 | 2.0, 152, 3 | 4.4, 327, 2 |
| | 1,000 | 3.3, 237, 3 | 6.2, 514, 3 |
| | 2,000 | 4.1, 410, 3 | no valid figure (machine 91% busy) |
| Conference, rooms of 10 | 250 | 1.6, 82, 22 | 2.1, 188, 25 |
| | 500 | 2.1, 71, 25 | 2.9, 239, 25 |
| | 1,000 | 2.8, 90, 31 | 3.7, 335, 24 |
| Browser phones | 100 | 1.8, 123, 2 | 2.7, 277, 4 |
| | 250 | 2.8, 256, 5 | 4.7, 524, 729; 2 calls failed |
| | 500 | 3.6, 474, 8 | **lost 88% of audio** |
| | 1,000 | 5.0, 909, 53 | not run |

With SRTP, Asterisk was clean at 300 calls (delay p99 5 ms), had a delay of 1 s
at 400 and lost audio at 500, though without SRTP its frame path carried 1,000.
We did not find why, and tried no tuning: treat it as what a default
installation did here, not as Asterisk's limit. Asterisk's recording is one
mixed channel; Engxip writes the two sides separately, twice the data.

New calls per second:

| | Engxip | Asterisk |
| --- | --- | --- |
| SIP over TCP | all answered at 800 | all at 400; 81% at 800 |
| SIP over TLS | all answered at 800 | 99% at 100 and 200, 98% at 400, 77% at 800 |
| Browser calls | all answered at 100 | all at 50; 76% at 100 |

Asterisk's TLS figures are the least reliable: it lost some registrations when
many simulated phones shared a connection, which real phones do not do.

### What could not be made equal

- Asterisk's native bridge does not decode audio. Engxip decodes and
  re-encodes every packet, so that it can record or inject audio at any moment.
- Asterisk sends RTCP and keeps RTP statistics; Engxip has no RTCP.
- Engxip keeps a SIP trace and a timeline of every call in memory, for
  debugging. Asterisk had nothing like it switched on.
- Engxip asks for a larger SIP receive buffer and gets 416 KB under Ubuntu's
  limit; Asterisk used the default 208 KB.
- Engxip was improved against this very load test. Asterisk was not tuned
  apart from the attempt above.
- Call records differ in format (JSON lines, CSV), and hold music in content.
- CPU is that of the PBX process. On loopback some kernel work for delivering a
  packet is done by, and charged to, the sender; for both PBXs.
- One run of each, with 10 sender threads in the generator (`-pacers 10`).

## Running it yourself

Linux or WSL, no root needed. The generator builds and starts its own PBX on
ports 15060 (SIP) and 18080 (API).

```bash
go run ./test/load -levels 500,1000,2000            # held calls
go run ./test/load -mode rate -rates 50,100,200,400 # calls per second
go run ./test/load -levels 500 -queued 200 -agents 100
go run ./test/load -levels 1000 -profile profiles   # also save pprof profiles
go run ./test/load -media srtp -transport tls       # encrypted
go run ./test/load -media web -levels 250           # browser phones
go run ./test/load -feature record                  # or conference, menu, app
go run ./test/load -api 4 -webhook-delay 100ms      # API clients and a webhook
go run ./test/load -h                               # every option
```

To compare with an installed Asterisk, add `-target asterisk`, and
`-asterisk-native-rtp=false` for the frame path. The generator starts a private
instance with its own directories and ports; one already running is not touched.
A row marked "could not keep up" is not a result: try more `-pacers`, or a
bigger machine.

To profile a PBX that is already running, start it with
`-pprof 127.0.0.1:6060` (loopback only; profiles can contain secrets), then:

```bash
go tool pprof http://127.0.0.1:6060/debug/pprof/profile?seconds=30
```
