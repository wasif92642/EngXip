# Integration

Send `Authorization: Bearer <API key>` with every request. WebSocket clients
that cannot set headers may use `?key=<API key>`; keep such URLs out of logs.

The key gives full control of the PBX. Keep it on your servers, never in code
that runs in a customer's browser.

## REST

Described in [`api/openapi.yaml`](../api/openapi.yaml), also served at
`/api/openapi.yaml`: extensions, trunks, routes, queues, registrations, calls,
history, voicemail and traces.

Start a call (click to call): ring extension 1001, then connect it to a number.

```bash
curl -H "Authorization: Bearer $KEY" -d '{"from":"1001","to":"00442079460000"}' \
  http://127.0.0.1:8080/api/v1/calls
```

Call a number and hand it to your application:

```json
{ "to": "1002", "app": "reminders" }
```

## Events

`GET /api/v1/events` is a WebSocket of JSON messages:

```json
{ "type": "call.started", "time": "2026-01-01T10:00:00Z", "data": { } }
```

| Type | When |
| --- | --- |
| `call.started`, `call.answered`, `call.ended` | call life cycle; `ended` carries the full record |
| `call.waiting_app`, `call.app_waiting` | a call needs an application |
| `queue.joined` | a caller entered a queue |
| `voicemail.new` | a message was saved |
| `recording.ready` | a call recording was saved ([recording](features.md#call-recording)) |
| `call.parked`, `conference.joined`, `conference.left` | parking and conferences |
| `extension.registration` | a phone registered or left |
| `trunk.error` | registration or health check failed |
| `security.banned` | an address was blocked after failed logins |

Events are not stored: a client that is disconnected or too slow misses them.
Read `/api/v1/history` to catch up.

## Webhooks

```yaml
webhooks:
  - url: https://crm.example.com/pbx
    secret: a-long-random-string
```

Every event is POSTed once, without retry, one at a time and in order. Up to
10,000 events wait for a slow receiver; beyond that they are dropped and the
log says so (`events dropped`). A receiver that takes 100 ms per request keeps
up with 10 events a second, and a call makes several events, so answer at once
and do the work afterwards. Verify
`X-Engxip-Signature: sha256=<hex>`, the HMAC-SHA256 of the body with your
secret.

## Call audio

This is how speech bots, transcription and other products plug in. Route a
number to `app:<name>`, wait for `call.app_waiting`, then open:

```
GET /api/v1/calls/{call_id}/media?send_rate=16000&recv_rate=24000
```

The call is answered when you connect (within `app_timeout`, default 20 s).
`send_rate` is what you receive, `recv_rate` what you send: 8000 (default),
16000, 24000 or 48000.

**Audio:** binary messages, 16-bit little-endian mono PCM. The PBX sends 20 ms
per message. Send pieces of any size; the PBX plays them in real time and holds
up to one minute.

**From the PBX** (text messages):

| Message | Meaning |
| --- | --- |
| `{"type":"start","call_id","from","to","app"}` | the call is connected |
| `{"type":"dtmf","digit":"1"}` | the caller pressed a key |
| `{"type":"mark","name","played_ms"}` | everything sent before your mark has been played |
| `{"type":"cleared","played_ms","dropped_ms"}` | what was heard and what was discarded |
| `{"type":"stop"}` | the call is over |

**From you** (text messages):

| Message | Effect |
| --- | --- |
| `{"type":"clear"}` | stop playing now, for example when the caller interrupts |
| `{"type":"mark","name":"x"}` | ask to be told when playback reaches this point |
| `{"type":"transfer","to":"1001"}` | hand the caller to an extension or queue |
| `{"type":"hangup"}` | end the call |

Closing the socket ends the call. Routing to `app:<name>` cannot yet listen in
on a call between two people.

A complete program: [`examples/gemini-agent`](../examples/gemini-agent).
