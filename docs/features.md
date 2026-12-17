# PBX features

Everything here is set up through the REST API. The examples use:

```bash
KEY=$(sudo cat /var/lib/engxip/api_key)
api() { curl -sS -H "Authorization: Bearer $KEY" "$@"; echo; }
URL=http://127.0.0.1:8080/api/v1
```

## Destinations

Inbound routes, menus, opening hours and fallbacks all point at one of these:

| Destination | Reaches |
| --- | --- |
| `ext:1001` | an extension |
| `group:sales` | a ring group |
| `queue:support` | a call queue |
| `ivr:main` | a menu |
| `hours:office` | a time-of-day switch |
| `conf:team` | a conference room |
| `voicemail:1001` | a mailbox, to leave a message |
| `app:assistant` | your own application ([integration](integration.md)) |

Extensions, queues, ring groups, menus, hours and conferences can each have a
number that phones dial. A number can belong to only one of them.

## Star codes

Dialled from an extension. Two rising beeps confirm a change; one low tone
means it was refused.

| Code | Does |
| --- | --- |
| `*97` | listen to your voicemail (7 deletes, # skips) |
| `*78` / `*79` | do not disturb on / off |
| `*72<number>` / `*73` | forward all your calls / stop forwarding |
| `*8` | pick up the oldest ringing call |
| `**<extension>` | pick up a call ringing at that extension |
| `*51` to `*59` | parking slots: see below |

Any extension may pick up any ringing extension or ring group call.

## Forwarding and do not disturb

```bash
api -X PUT $URL/extensions/1001 -d '{"dnd":false,"forward":{"busy":"1002","no_answer":"600"}}'
```

`forward.always`, `busy` and `no_answer` take a number. A `PUT` replaces the
extension's settings, so send `voicemail`, `allow_outbound` and `name` too if
you use them (the password may be left out).

Forwarding to an outside number needs `allow_outbound` on the forwarding
extension. An extension calling in needs it too. **Incoming trunk calls are not
forwarded outside unless you also set `forward_external`:**

```bash
api -X PUT $URL/extensions/1001 -d '{"allow_outbound":true,"forward_external":true,"forward":{"no_answer":"03001234567"}}'
```

It is off by default because it lets an incoming call spend money. Once it is
on, anyone who can register as that extension, or use its phone, can dial
`*72` and point your incoming calls at a paid number. So:

- use a long random password, and switch it on only where needed;
- set `max_channels` on the trunk, which also limits a forwarding loop (a
  target that sends the call back to you);
- check how your provider treats caller ID: without `caller_id` on the trunk,
  the original caller's number is sent, which some providers refuse.

Only the API sets `forward_external`; no star code does.

## Ring groups

```bash
api -X PUT $URL/ring-groups/sales -d '{"number":"600","members":["1001","1002"],"ring_timeout":20,"fallback":"voicemail:1001"}'
```

All members ring at once. Members with do not disturb on are skipped.

## Menus (IVR)

```bash
api -X PUT $URL/prompts/welcome --data-binary @welcome.wav
api -X PUT $URL/ivrs/main -d '{"number":"700","prompt":"welcome","options":{"1":"group:sales","2":"queue:support"},"direct_dial":true,"fallback":"ext:1001"}'
```

`direct_dial` lets callers key in an extension number. After `retries` (2)
rounds of no or wrong input the call goes to `fallback`. Without a prompt the
caller hears two beeps.

## Opening hours

```bash
api -X PUT $URL/hours/office -d '{"timezone":"Asia/Karachi","days":["mon","tue","wed","thu","fri"],"start":"09:00","end":"18:00","holidays":["2026-12-25"],"open":"ivr:main","closed":"voicemail:1001"}'
api -X PUT $URL/inbound-routes/main -d '{"trunk":"main","number":"*","destination":"hours:office"}'
```

An `end` earlier than `start` means a night shift that belongs to the day it
started on.

## Transfer, parking and pickup

- **Blind transfer:** use your phone's transfer button.
- **Attended transfer:** call the second person, then use your phone's
  attended transfer to connect the two (SIP REFER with Replaces). The web phone
  does blind transfer only.
- **Park:** blind-transfer the call to `*51`. Dial `*51` from any extension to
  take it. After 3 minutes it rings the extension that parked it.
  `GET /api/v1/parking` lists occupied slots.

## Conferences

```bash
api -X PUT $URL/conferences/team -d '{"number":"800","pin":"4321","max_members":20}'
```

Press `*` to mute or unmute yourself. Conferences are not recorded.

## Call recording

Set `"record":true` on an extension or a trunk, or control one call:

```bash
api -X POST   $URL/calls/<call id>/recording   # start
api -X DELETE $URL/calls/<call id>/recording   # stop
api $URL/recordings
api $URL/recordings/<id>/audio -o call.wav
api -X DELETE $URL/recordings/<id>
```

Recordings are stereo WAV, one side per channel, in `data_dir/recordings`.
They cover two-party conversations, not menus, voicemail or conferences. They
are kept until you delete them, so watch the disk. Many countries require you
to tell people they are being recorded.

## Blocking callers

```bash
api -X PUT $URL/blocked/spam -d '{"number":"+1900*","note":"premium-rate callbacks"}'
```

The number is compared with what the trunk sends. A trailing `*` matches a
prefix.

## Audio files

WAV, 16-bit mono PCM, up to 10 MB.

| Upload | Used for |
| --- | --- |
| `PUT /api/v1/prompts/<name>` | menu prompts |
| `PUT /api/v1/prompts/moh` | hold and queue music |
| `PUT /api/v1/extensions/<number>/greeting` | that mailbox's greeting |

## Events

Besides the call events: `call.parked`, `conference.joined`, `conference.left`
and `recording.ready`.
