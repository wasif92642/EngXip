# Engxip

### The phone system your code can drive

An open-source SIP PBX for Ubuntu, built for APIs and AI voice agents. SIP
trunks and browser phones on one side; a REST API, live events and call audio
for your own applications on the other.

![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue)
![Written in Go](https://img.shields.io/badge/Go-no%20cgo-00ADD8)
![Status: early](https://img.shields.io/badge/status-early%200.1-orange)

- 🤖 **AI-ready, not AI-locked.** One WebSocket hands your program the caller's
  voice and plays its reply. Plug in any model.
- ⚡ **Fast.** Answered every call at 1,200 new calls per second in our tests.
- 🪶 **Light.** 2,000 live calls in 156 MiB of memory.
- 🔍 **Explains itself.** Every call has a timeline and a SIP ladder, and a
  failed one says what to check, in plain words.
- 📦 **One binary.** No modules to choose and no dialplan to learn.
- 🔓 **Open.** Apache-2.0: use it, change it, build products on it.

> **Status: early (0.1).** The features below work in automated tests and, for
> browser calls, in a real browser. It has **not** yet been tested against a
> commercial SIP provider, and load only with simulated phones on one machine
> ([Performance](docs/performance.md)). Do not put production traffic on it yet.

## See it

The bundled web phone, in a real call between two browser tabs:

![Web phone during a call](docs/images/web-phone.png)

The console: trunk problems with a suggested fix, and any call taken apart,
step by step:

<p align="center">
  <img src="docs/images/console-call.png" width="720"
       alt="Console showing a trunk problem, the call list and one call's timeline and SIP ladder">
</p>

## How it fits together

```mermaid
flowchart LR
    T["SIP providers<br/>(phone numbers)"] <--> P
    B["Web phone<br/>(browser)"] <--> P
    S["SIP softphones"] <--> P
    P["<b>Engxip</b><br/>routing, queues, menus,<br/>recording, conferences"]
    P <-- "live call audio" --> A["AI voice agent<br/>or speech bot"]
    C["CRM, dashboard,<br/>billing"] -- "REST API" --> P
    P -- "events, webhooks" --> C
```

### An AI agent answering a call

```mermaid
sequenceDiagram
    participant Caller
    participant PBX as Engxip
    participant App as Your program
    participant AI as Any AI model
    Caller->>PBX: calls your number
    PBX->>App: event: call.app_waiting
    App->>PBX: opens the audio WebSocket
    PBX->>Caller: answers
    loop the conversation
        Caller->>PBX: speaks
        PBX->>App: audio
        App->>AI: audio
        AI->>App: reply
        App->>PBX: audio
        PBX->>Caller: plays the reply
    end
```

The [Gemini example](examples/gemini-agent) does exactly this. In our test with
Gemini Live the agent replied about 1.3 s after the caller stopped speaking,
0.9 s with a shorter wait setting, nearly all of it spent at the model.

## Engxip vs Asterisk

![Chart: Engxip answered every call at 1,200 new calls per second against 400 for Asterisk, used 156 against 731 MiB with 2,000 calls, 3.3 against 6.2 CPU cores recording 1,000 calls, and lost no audio with 500 encrypted calls where Asterisk lost 32%](docs/images/comparison.svg)

| Where Engxip is ahead | Where Asterisk is ahead |
| --- | --- |
| More new calls per second | Over twenty years in production |
| Far less memory per call | Tested with many providers and phones |
| Less CPU for recording, conferences and browser calls | Many more features: BLF, presence, paging, fax |
| One REST API, one event stream, one audio socket | Many codecs, including wideband, and transcoding |
| A readable reason when a call fails | RTCP, and established ways to run several servers |
| One binary to install | A large community and plenty of help |

Asterisk is mature and excellent. Choose it for an office phone system today.
Choose Engxip to build phone features into your own software. The numbers
come from one machine with Asterisk nearly as installed, so measure your own
case: [how we tested](docs/performance.md#compared-with-asterisk).

## What it does

- **SIP trunks** of any vendor: IP authentication or username and password, with
  or without registration, over UDP, TCP or TLS, with optional SRTP.
  Failover between trunks.
- **Phones**: a bundled web phone (WebRTC) and standard SIP softphones.
- **PBX features**: extensions, ring groups, queues, voicemail, menus (IVR),
  opening hours, conferences, call recording, forwarding, do not disturb,
  parking, pickup, blind and attended transfer, caller blocking, inbound and
  outbound routing. See [PBX features](docs/features.md).
- **Integration**: REST API with OpenAPI description, event WebSocket, signed
  webhooks, and two-way audio streaming for applications such as voice bots.
  AI is not built in; see the separate [Gemini example](examples/gemini-agent).
- **Debugging**: every call has a timeline, a SIP ladder, per-leg audio
  statistics and a plain-language explanation of failures.

## Quick start

On Ubuntu with [Go](https://go.dev/dl/) 1.27.5 or newer, git and make
(`sudo apt install git make`):

```bash
git clone <your repository URL> engxip
cd engxip
bash scripts/dev.sh       # leave this running
bash scripts/seed-dev.sh  # in another terminal: extensions 1001 and 1002
```

Open <http://localhost:8080> in two tabs, register one as 1001 and one as 1002
(passwords are in `scripts/seed-dev.sh`) and call. Tick "test tone" if you have
no microphone.

The development script uses a public API key. For a real installation follow
[Getting started](docs/getting-started.md).

## Documentation

| Guide | For |
| --- | --- |
| [Getting started](docs/getting-started.md) | install, configure, first trunk |
| [PBX features](docs/features.md) | menus, queues, recording, star codes and more |
| [SIP trunks](docs/trunks.md) | connect a provider, every setting explained |
| [Debugging](docs/debugging.md) | find out why a call failed |
| [Integration](docs/integration.md) | REST, events, webhooks, call audio |
| [Architecture](docs/architecture.md) | how it is built and how it can scale |
| [Performance](docs/performance.md) | measured capacity of one server, and how to measure yours |
| [Comparison with Asterisk](docs/comparison.md) | what is better, what is missing |
| [Roadmap](docs/roadmap.md) | what comes next |

## Help wanted

The project is young, and these help most:

- **Try it with your SIP provider** and report what works and what does not.
- **Try your softphone or desk phone.**
- **Run the load test** on a real server: `go run ./test/load`.
- **Pick from the [roadmap](docs/roadmap.md):** Opus and G.722, RTCP,
  PostgreSQL, presence.

## Contributing

Read [CONTRIBUTING.md](CONTRIBUTING.md). [CLAUDE.md](CLAUDE.md) is a short map
of the code for people and coding assistants. Report security problems as
described in [SECURITY.md](SECURITY.md).

## License

[Apache-2.0](LICENSE).
