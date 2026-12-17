# Getting started

## Install on an Ubuntu server

You need Go 1.27.5 or newer, git and make.

```bash
make build
sudo bash deploy/install.sh
```

To install on a server without Go, build the archive on your own machine, copy
it over and run the installer there:

```bash
make package                      # dist/engxip-linux-amd64.tar.gz
scp dist/engxip-linux-amd64.tar.gz user@server:
ssh user@server
tar xzf engxip-linux-amd64.tar.gz
cd engxip-linux-amd64 && sudo bash deploy/install.sh
```

This creates a `engxip` user, puts the binary in `/usr/local/bin`, settings
in `/etc/engxip/engxip.yaml`, data in `/var/lib/engxip`, and starts the
`engxip` service.

```bash
sudo systemctl status engxip
sudo journalctl -u engxip -f
sudo cat /var/lib/engxip/api_key
```

## Settings

All keys, with defaults, are in [`engxip.example.yaml`](../engxip.example.yaml).
The ones that usually matter:

- `sip.external_ip`: your public address, needed when the server is behind NAT.
  Without it callers hear nothing.
- `sip.wss`, `sip.cert`, `sip.key`: needed for web phones on other computers.
- `api.cert`, `api.cert_key`: serve the API and web phone over HTTPS. Browsers
  only allow the microphone on HTTPS or `localhost`. The web phone connects to
  `wss://<host>:7443`, so set `sip.wss: 0.0.0.0:7443`.

A certificate from Let's Encrypt works for both.

## Firewall

| Port | Protocol | For |
| --- | --- | --- |
| 5060 | UDP, TCP | SIP |
| 5061 | TCP | SIP over TLS |
| 7443 | TCP | SIP over WSS (web phones) |
| 20000-30000 | UDP | audio |
| 8080 | TCP | API and web console: trusted addresses only |

## First steps

```bash
KEY=$(sudo cat /var/lib/engxip/api_key)
api() { curl -sS -H "Authorization: Bearer $KEY" "$@"; echo; }

# An extension. Pick a long random password.
api -X PUT http://127.0.0.1:8080/api/v1/extensions/1001 \
  -d '{"password":"CHANGE-ME-long-random","voicemail":true,"allow_outbound":true}'

# A queue that falls back to voicemail.
api -X PUT http://127.0.0.1:8080/api/v1/queues/support \
  -d '{"number":"700","members":["1001"],"max_wait":60,"fallback":"voicemail:1001"}'
```

Then [connect a trunk](trunks.md).

## Phones

The web phone is at the API address. For a SIP softphone use:

| Setting | Value |
| --- | --- |
| Server / domain | the PBX address |
| User and authentication user | the extension number |
| Password | the extension password |
| Audio codecs | PCMU (G.711u) or PCMA (G.711a) |

## Dialling

| Number | Does |
| --- | --- |
| an extension | rings all its devices, then voicemail |
| a queue number | joins the queue |
| `*97` | your voicemail: `7` deletes, `#` skips |
| anything else | the outbound route with the longest matching prefix |

To replace the beep greeting, put a 16-bit mono WAV file at
`<data_dir>/greetings/<extension>.wav`.
