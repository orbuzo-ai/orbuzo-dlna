# Development

- [Requirements](#requirements)
- [Build and test](#build-and-test)
- [Talk to it by hand](#talk-to-it-by-hand)
- [Run it inside Orbuzo](#run-it-inside-orbuzo)
- [Test against a real media server](#test-against-a-real-media-server)
- [The tests](#the-tests)
- [Debugging](#debugging)
- [Rules to keep](#rules-to-keep)

## Requirements

- Go 1.27 or later.
- To build release zips: `zip` and `jq`, plus `lipo` and `codesign` for the Mac build (macOS
  only). CI builds releases on macOS, so you rarely need these locally.

## Build and test

```sh
make test      # go test ./...
make race      # go test -race ./... (needs cgo, so a C compiler)
make lint      # gofmt check and go vet
make build     # ./source-type for this computer, version 0.0.0-dev
make windows   # build/windows-amd64/source-type.exe
make dist VERSION=1.2.3   # every release zip plus orbuzo-source-plugin.json, in dist/
```

The version comes from `-ldflags "-X main.version=…"`. Orbuzo checks that it matches the release
tag and the manifest, so releases always set it.

## Talk to it by hand

The plugin is a normal program that reads JSON-RPC lines on stdin. It answers on stdout and logs
on stderr. Keep stdin open while it works, because closing it means "exit":

```sh
make build
{
  echo '{"jsonrpc":"2.0","id":1,"method":"getSourceTypeInfo","params":{"protocol":"1.0"}}'
  echo '{"jsonrpc":"2.0","id":2,"method":"setOptions","params":{"server":null}}'
  sleep 3
  echo '{"jsonrpc":"2.0","id":3,"method":"getItems","params":{"parent_id":null}}'
  sleep 3
  echo '{"jsonrpc":"2.0","id":4,"method":"shutdown"}'
} | ./source-type
```

To test `download` by hand, you need something listening for the `PUT`, for example a small
`python3 -m http.server`-style script that accepts PUT, at `http://127.0.0.1:<port>/`.

## Run it inside Orbuzo

Use a debug build of Orbuzo Desktop. It has **View › Source traffic**, which shows every JSON-RPC
line live.

- **As users get it:** `make windows`, zip `build/windows-amd64/source-type.exe`, then in
  Orbuzo choose **Sources › Plugins… › Install from this computer › Install from a file…**. This
  runs the same checks as an install from GitHub.
- **Without installing:** set the `ROBOLIB_SOURCE_TYPES_DIR` environment variable to a folder
  that holds a folder with your build, and start Orbuzo:

  ```text
  C:\dev\plugins\           ← ROBOLIB_SOURCE_TYPES_DIR
    dlna\
      source-type.exe
  ```

  After a rebuild, restart Orbuzo (or the source) so it starts the new program.

Logs (stderr) are in `%LOCALAPPDATA%\Orbuzo\logs\source-types\` on Windows and
`~/Library/Caches/Orbuzo/logs/source-types/` on a Mac.

> **Windows and WSL:** a build made in WSL2 and run on Windows sees the Windows network, which is
> what you want. Running the Linux build inside WSL2 usually finds no servers, because WSL2's NAT
> network does not pass multicast.

## Test against a real media server

[MiniDLNA](https://sourceforge.net/projects/minidlna/) is small and easy to run in a container:

```sh
mkdir -p ~/dlna-media && cp some-recordings/*.mp3 ~/dlna-media/
docker run --rm --net=host \
  -v ~/dlna-media:/media:ro \
  -e MINIDLNA_MEDIA_DIR=/media -e MINIDLNA_FRIENDLY_NAME="Test NAS" \
  vladgh/minidlna
```

With `--net=host` on Linux, discovery finds it. Elsewhere, publish port 8200 and type
`http://127.0.0.1:8200/rootDesc.xml` as the **Media server** setting.

Other good servers to try: [Gerbera](https://gerbera.io/), [Jellyfin](https://jellyfin.org/)
(enable the DLNA plugin), Plex (enable DLNA in settings), and the media server in your NAS.
Please record what you find in [servers.md](servers.md).

## The tests

- `internal/jsonrpc`: the connection, through pipes. Results, errors, cancellation,
  notifications, end of input, oversized answers.
- `internal/upnp`: parsing real-world XML (`testdata/minidlna-browse.xml`, embedded devices,
  Latin-1, `&nbsp;`, faults), durations, protocolInfo, SSDP messages, and one SOAP round trip
  against `httptest`.
- `internal/plugin`: the whole plugin, driven over a real JSON-RPC connection by a fake host,
  against fake media servers (`fake_test.go`). Those are `httptest` servers that speak enough
  ContentDirectory to browse, search and serve files. A fake sink receives downloads. Discovery
  is replaced through the `Network` interface, because tests can't rely on multicast.

When you fix a server-specific bug, add that server's XML to `internal/upnp/testdata/`, or its
behaviour to the fake server, with a test.

## Debugging

- **Nothing on stdout but protocol.** A stray `fmt.Println` breaks the stream, and Orbuzo kills
  the process. Use `log.Printf`, which goes to stderr.
- **Source traffic** in a debug build of Orbuzo shows each request, its answer and its timing.
- **Discovery** problems: run the plugin by hand as above and read the `found N media server(s)`
  log line. Then try the server's description URL as the setting, which skips discovery.
- **Wireshark** with the filter `ssdp || http` shows the M-SEARCH, the answers, and the SOAP
  calls.

## Rules to keep

These come from the Orbuzo protocol, and reviewers will check them:

1. stdout is for protocol messages only.
2. Never read or write the user's files, and never send or accept a path.
3. Keep `getItems` and `search` fast. Download only in `download`.
4. Keep item ids stable. Never build them from titles or positions.
5. Answer every request, with a result or an error. Error messages are plain sentences for the
   user.
6. Stop promptly on `$/cancelRequest`, `shutdown`, or end of stdin.
7. Never log passwords, tokens, search queries, sink addresses, file contents or full media URLs.
8. Ignore fields you don't know.
