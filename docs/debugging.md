# Debugging calls and trunks

No packet capture, log digging or restart is needed. The PBX keeps the SIP
messages of the last 1000 dialogs in memory.

All examples use:

```bash
api() { curl -sS -H "Authorization: Bearer $KEY" "http://127.0.0.1:8080/api/v1/$1"; echo; }
```

The web console (the page with the web phone) shows the same information.

## A trunk does not work

```bash
api status/trunks
```

Look at `registered`, `reachable`, `last_code`, `last_error` and `hint`. Then
read the conversation with the provider:

```bash
api "status/trunks/main/trace?format=text"
```

```
10:02:11.101  PBX --> 198.51.100.7:5060     UDP  REGISTER sip:sip.provider.example SIP/2.0
10:02:11.140  PBX <-- 198.51.100.7:5060     UDP  SIP/2.0 401 Unauthorized
10:02:11.142  PBX --> 198.51.100.7:5060     UDP  REGISTER sip:sip.provider.example SIP/2.0
10:02:11.180  PBX <-- 198.51.100.7:5060     UDP  SIP/2.0 403 Forbidden
```

(A first `401` is normal: it is the password challenge.)

## A call failed or sounded wrong

```bash
api calls              # live
api history            # finished
api calls/ID           # timeline, audio statistics, diagnosis
api calls/ID/ladder    # SIP messages of every leg, as a diagram
api calls/ID/trace     # the same with full message text
```

`diagnosis` says in words what to check, for example that no audio was received
from one side, or what a SIP error code usually means.

For each leg, `rx_packets` counts audio received from that side:

| You see | Likely cause |
| --- | --- |
| `rx_packets` 0 | firewall blocks UDP 20000-30000, or `sip.external_ip` is wrong |
| `lost` high | network congestion or Wi-Fi |
| `jitter_ms` above 30 | unstable network |

## A call never appears

The request was refused before it became a call, or never arrived:

```bash
api "sip/messages?q=198.51.100.7"     # by address, number or any text
```

- Nothing at all: firewall, wrong port, or the provider sends elsewhere.
- `407` and nothing more: the source address is not one of any trunk's
  addresses, so it was treated as an extension. Add it to `allowed_ips`.
- `403` from the PBX: wrong extension password, or the address is blocked for
  10 minutes after 10 failures.

## Sharing a trace

Digest responses and SRTP keys are removed, but traces still contain phone
numbers, names and IP addresses. Remove them before posting.

Traces are lost on restart. Call records (with diagnosis) are kept in
`<data_dir>/cdr.jsonl`.
