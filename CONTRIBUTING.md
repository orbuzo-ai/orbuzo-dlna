# Contributing

Thank you for helping. This plugin is small on purpose, and it doubles as the reference
implementation of the Orbuzo source protocol. So clarity matters as much as features.

## Reporting a problem

[Open an issue](https://github.com/orbuzo-ai/orbuzo-dlna/issues/new/choose) and say:

- which media server you use (product and version, or NAS model and firmware);
- which operating system Orbuzo runs on;
- what you did, what you expected, and what happened;
- the plugin's log, if it helps. It is in `%LOCALAPPDATA%\Orbuzo\logs\source-types\` on Windows or
  `~/Library/Caches/Orbuzo/logs/source-types/` on a Mac. Read it before you attach it. The plugin
  keeps search terms and addresses out of it, but server and file names can appear.

Testing against a server nobody has tried yet is very useful too. See
[docs/servers.md](docs/servers.md) for what to check.

**Security problems** go through [SECURITY.md](SECURITY.md), not public issues.

## Changing the code

1. Read [docs/architecture.md](docs/architecture.md) and
   [docs/development.md](docs/development.md).
2. Keep the [rules](docs/development.md#rules-to-keep) the protocol sets. Reviewers check them.
3. Add or update tests. A fix for one server's behaviour comes with that server's XML in
   `internal/upnp/testdata/`, or the behaviour in the fake server, so it stays fixed.
4. Run `make lint test` (or `gofmt -l .`, `go vet ./...` and `go test ./...`).
5. Update the docs and [CHANGELOG.md](CHANGELOG.md) under *Unreleased* when behaviour changes.
6. Open a pull request that says what changed and why, and how you tested it, against which
   servers.

### Style

- Standard Go: `gofmt`, `go vet`, and the usual idioms.
- Comments explain *why*. A reader new to UPnP should be able to follow the code.
- Messages that reach the user (`jsonrpc.Error` messages, status messages) are plain sentences,
  with no jargon, error codes or URLs.
- Prefer the standard library. Discuss new dependencies in an issue first.

### Things that need extra care

- **Item ids** (`<UDN>|<object id>`). Changing their format makes Orbuzo forget what every user
  already imported. Don't.
- **The plugin id** `orbuzo.dlna` never changes.
- **Options.** A new option must have a default that keeps existing sources working, because
  sources saved before it existed don't send it.
- **Anything that opens a listening socket, or reads or writes files**, is out of scope by
  design.

## Licence

By contributing, you agree that your contributions are licensed under the [MIT License](LICENSE).
