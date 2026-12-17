# Comparison with Asterisk

Asterisk has more than twenty years of production use and far more features.
Engxip aims to be easier for one job: trunks and software phones, driven by
other programs.

## Where Engxip aims to be better

| Task | Asterisk | Engxip |
| --- | --- | --- |
| Configure | several `.conf` files and a dialplan language, or a GUI on top | JSON objects through a REST API |
| See why a call failed | enable loggers, read the console or capture packets; external tools for ladders | timeline, ladder, statistics and a hint per call, in the API and browser |
| Check a trunk | CLI commands and logs | one status request with the last error and what to check |
| Connect an application | AMI, AGI, ARI, external media or WebSocket channels | one REST API, one event stream, one audio socket |
| Install | packages or source build with many modules | one binary |

These describe design differences. Capacity and speed have been measured side by
side on one machine; see
[Performance](performance.md#compared-with-asterisk). There has been no measured
comparison of audio quality or reliability.

## What Asterisk has and Engxip does not (yet)

- Proven reliability and interoperability with many providers and devices.
- A dialplan language: Engxip offers fixed building blocks and your own
  applications, not arbitrary call logic.
- BLF and presence, message-waiting lamps, paging and intercom, follow-me,
  queue announcements and agent login, listen or barge on a live call, fax.
- Many codecs with transcoding (Engxip has G.711 only) and video.
- Realtime database configuration, clustering guides, a large ecosystem.
- Analog, ISDN and other hardware (out of scope for Engxip).

If you need these today, use Asterisk or FreeSWITCH.
