# Contributing

Contributions of all sizes are welcome: code, tests, documentation, and reports
of how a particular SIP provider behaves.

## Set up

You need Linux (Ubuntu or WSL), Go 1.27.5 or newer and make
(`sudo apt install make`). No other services, no C compiler and no hardware
phones.

```bash
make check         # must pass before you open a pull request
bash scripts/dev.sh   # run a local instance
```

The tests in `test/e2e` start the PBX and drive it with simulated phones and
providers on loopback addresses, so you can develop trunk features without a
SIP account.

## Make a change

1. For anything larger than a fix, open an issue first and describe the problem.
   Read the scope rules in [CLAUDE.md](CLAUDE.md).
2. Work on a branch. Keep the pull request about one thing.
3. Add or update tests. A bug fix starts with a test that fails.
4. Update `docs/` and `api/openapi.yaml` when behaviour or the API changes.
5. Describe what you changed, why, and how you tested it.

## Reporting a provider problem

This is one of the most useful things you can send. Include the trunk settings
(without passwords), the output of
`GET /api/v1/status/trunks/<name>/trace?format=text`, and what you expected.
Remove phone numbers, IP addresses and account names before posting: traces
contain them.

## Licensing

By contributing you agree that your work is licensed under Apache-2.0, the
licence of this project. Do not copy code from GPL-licensed PBXs such as
Asterisk or FreeSWITCH modules into this repository.
