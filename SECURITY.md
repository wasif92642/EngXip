# Security policy

A PBX is a target: a weakness can cost real money in fraudulent calls.

## Reporting

Please do not open a public issue for a vulnerability. Use GitHub's "Report a
vulnerability" button on the Security tab of the repository (maintainers: enable
private vulnerability reporting when the repository is created).

## Running it safely

- Never expose the API (port 8080) to the internet without TLS and a firewall.
- Use long random SIP passwords. Never use the ones in `scripts/seed-dev.sh`.
- Restrict SIP ports to your providers' and users' addresses where you can.
- Give `allow_outbound` only to extensions that need it, and ask your provider
  for a spending limit.
- `forward_external` lets incoming calls go back out on a trunk. Leave it off
  unless an extension really forwards to a mobile, and then use a strong
  password and a trunk `max_channels` limit ([details](docs/features.md#forwarding-and-do-not-disturb)).
- `data/` holds password hashes, trunk passwords, the API key and recordings.
  Keep it readable by the service user only, and back it up securely.

## Known limits

- Digest authentication uses MD5, as most SIP devices require. Use TLS or WSS
  so that it cannot be captured on the network.
- There is one API key with full access: no roles yet.
- Failed logins are rate limited per IP address, and held in memory only.
- The project has not had an independent security review.
