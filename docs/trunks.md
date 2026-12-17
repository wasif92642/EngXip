# SIP trunks

A trunk is a connection to a provider or gateway. There is no list of supported
vendors: you describe how your provider behaves with the settings below.

## The two common kinds

**IP authentication** (the provider knows your public IP):

```json
{
  "host": "sip.provider.example",
  "allowed_ips": ["203.0.113.0/24"],
  "caller_id": "15550100",
  "qualify": true
}
```

**Username and password with registration:**

```json
{
  "host": "sip.provider.example",
  "username": "account123",
  "password": "from-your-provider",
  "register": true,
  "qualify": true
}
```

Some providers want a password on calls but no registration: leave `register`
out.

```bash
api -X PUT http://127.0.0.1:8080/api/v1/trunks/main -d @trunk.json
api http://127.0.0.1:8080/api/v1/status/trunks
```

## Routes

Inbound (which numbers go where):

```bash
api -X PUT http://127.0.0.1:8080/api/v1/inbound-routes/reception \
  -d '{"trunk":"main","number":"15550100","destination":"queue:support"}'
```

Outbound (which trunk a dialled number uses). Here `00...` becomes `+...` and
tries `main`, then `backup`:

```bash
api -X PUT http://127.0.0.1:8080/api/v1/outbound-routes/international \
  -d '{"prefix":"00","strip":2,"prepend":"+","trunks":["main","backup"]}'
```

The next trunk is tried when one does not answer, rejects the login, rejects the
media, or returns 500, 502, 503 or 504. It is not tried when the called number
is busy, unknown or declines.

## All settings

| Setting | Use it when |
| --- | --- |
| `host`, `port`, `transport` | `udp` (default), `tcp` or `tls` |
| `username`, `password` | the provider authenticates by account |
| `auth_username` | the login name differs from the SIP user |
| `register`, `register_expiry` | the provider needs to learn your address |
| `outbound_proxy` | requests go through a different `host:port` |
| `from_user`, `from_domain` | the provider requires a specific From header |
| `caller_id` | the number to show. Without it, the extension number |
| `send_pai`, `send_rpid` | the caller ID must travel in P-Asserted-Identity or Remote-Party-ID |
| `headers` | extra headers the provider asks for |
| `allowed_ips` | inbound calls come from addresses other than `host` |
| `codecs` | order of preference: `PCMU`, `PCMA` |
| `srtp` | the provider encrypts audio (SDES). Use with `tls` |
| `dtmf` | `info` if key presses are lost with the default (`rfc4733`) |
| `nat` | the provider is behind NAT and its Contact address is unreachable |
| `qualify` | check the trunk with OPTIONS every 30 seconds |
| `max_channels` | your plan limits simultaneous calls |
| `record` | record every call on this trunk ([recording](features.md#call-recording)) |
| `inbound_strip_prefix`, `inbound_add_prefix` | rewrite received numbers before matching routes |

## How inbound calls are recognised

By source address: `host` (including its DNS and SRV results) and
`allowed_ips`. If several accounts share an address, the one whose `username`
matches the called number wins. A caller from any other address must log in as
an extension.

## Not supported yet

- Codecs other than G.711 (no G.729, G.722 or Opus on trunks).
- DTLS-SRTP, 100rel/PRACK, session timers started by the PBX, T.38 fax.
- IPv6.
- TLS client certificates.

If your provider needs one of these, please [open an issue](../CONTRIBUTING.md).
