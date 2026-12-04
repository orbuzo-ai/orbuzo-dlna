# Orbuzo DLNA plugin

[![CI](https://github.com/orbuzo-ai/orbuzo-dlna/actions/workflows/ci.yml/badge.svg)](https://github.com/orbuzo-ai/orbuzo-dlna/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

A source plugin for [Orbuzo Desktop](https://orbuzo.ai) that browses the **DLNA and UPnP media
servers on your own network**, such as a NAS, MiniDLNA, Jellyfin, Plex or Gerbera, and imports
their recordings into Orbuzo.

It is also the **reference implementation** of the Orbuzo source protocol (version 1.0). If you
are writing a plugin of your own, start with [docs/architecture.md](docs/architecture.md).

- [What it does](#what-it-does)
- [Install](#install)
- [Set up a source](#set-up-a-source)
- [Privacy and security](#privacy-and-security)
- [Troubleshooting](#troubleshooting)
- [Development](#development)
- [Documentation](#documentation)

## What it does

- **Finds your media servers** with SSDP, the discovery protocol every DLNA server speaks. No
  setup needed on most home networks.
- **Browses them** folder by folder, the way your server organises them, and lists the audio and
  video files. Photos and other files are left out, because Orbuzo has nothing to do with them.
- **Searches them**, on servers that support ContentDirectory search.
- **Finds subtitles**, both subtitle files a server lists beside a video and Samsung-style caption
  links. Orbuzo imports subtitle text in seconds and doesn't need to transcribe anything.
- **Downloads the smallest file that is enough.** If your server offers an audio-only version of
  a video, the plugin takes that, because Orbuzo needs only the speech.

It does **not** play media, control TVs or speakers, or serve files to other devices. It reads
from media servers and nothing else.

## Install

In Orbuzo Desktop, open **Sources › Plugins…**, choose **Find**, and install **DLNA media
server**.

To install a build by hand, download the zip for your computer from the
[latest release](https://github.com/orbuzo-ai/orbuzo-dlna/releases/latest) and choose **Install
from this computer › Install from a file…** in the same window. The app checks the zip, unpacks
it, and starts it once to make sure it works.

| Computer | Zip |
|---|---|
| Windows, Intel or AMD | `orbuzo-dlna_<version>_windows_amd64.zip` |
| Windows on ARM | `orbuzo-dlna_<version>_windows_arm64.zip` |
| Mac, Apple silicon or Intel | `orbuzo-dlna_<version>_darwin_universal.zip` |

## Set up a source

Choose **Add a source…** and pick **DLNA media server**. It has one setting:

| Media server | What you get |
|---|---|
| *(empty)* | Every media server on your network, each as a folder at the top of the source. |
| A server's name, such as `Living room NAS` | That server only. Its own folders are the top of the source. |
| An IP address or host name, such as `192.168.1.20` or `nas.local` | The server at that address. The plugin also asks that address directly, which helps when discovery doesn't reach it. |
| The address of its description file, such as `http://192.168.1.20:8200/rootDesc.xml` | That server, without any discovery. Use this when nothing else finds it, for example over a VPN. |

You can set up several sources from this plugin, one per server, for example.

## Privacy and security

- **Your network, nothing else.** The plugin talks only to media servers on your local network
  and to Orbuzo on your own computer. It never reads or writes your files. Orbuzo decides where
  downloads are saved.
- **No listening ports.** It is a client only: it does not run a web server or accept
  connections, so it doesn't open your firewall.
- **Downloads go only to Orbuzo.** A downloaded file is sent to a one-time address on
  `127.0.0.1` that Orbuzo opens for that file. The plugin refuses any other destination.
- **It won't fetch from your own computer on a server's say-so.** If a device on your network
  lists a file at an address on your computer, such as `http://127.0.0.1:…`, the plugin ignores
  it. The exception is a media server that runs on your computer itself.
- **Logs stay on your computer** and never contain search terms, download addresses or tokens.
  Orbuzo keeps them in `%LOCALAPPDATA%\Orbuzo\logs\source-types\` on Windows and
  `~/Library/Caches/Orbuzo/logs/source-types/` on a Mac.

Found a security problem? See [SECURITY.md](SECURITY.md).

## Troubleshooting

**"No media servers answered on your network."**

1. Check that the server is switched on, and that its DLNA or UPnP feature is enabled. Many NAS
   systems ship with it turned off.
2. Make sure this computer is on the same network as the server, not a guest Wi-Fi network.
   Some access points block discovery between wireless devices ("client isolation", "AP
   isolation").
3. A VPN can carry discovery to the wrong network. Disconnect it, or type the server's address
   in the source's settings.
4. If you know the server's IP address, type it in the **Media server** setting. If that fails
   too, type the full address of its description file. On MiniDLNA it is
   `http://<address>:8200/rootDesc.xml`. Your server's documentation, or a UPnP tool, shows the
   address on other servers.

**A folder looks empty.** The plugin lists only audio and video. A folder of photos looks empty
on purpose.

**A file has no subtitles in Orbuzo, but has them on my TV.** Some servers only send subtitle
links to the TV models they recognise. Please
[open an issue](https://github.com/orbuzo-ai/orbuzo-dlna/issues/new/choose) and name your server.

**Search says the server can't search.** Not every server supports it. MiniDLNA does; some
others don't, or only on some versions. Browse the folders instead.

## Development

You need [Go](https://go.dev/dl/) 1.27 or later.

```sh
make test       # run the tests
make build      # build ./source-type for this computer
make windows    # build build/windows-amd64/source-type.exe
make dist       # build every release zip and the manifest in dist/ (needs zip, jq; lipo for Mac)
```

The plugin speaks JSON on stdin and stdout, so you can try it without Orbuzo:

```sh
make build
printf '%s\n' \
  '{"jsonrpc":"2.0","id":1,"method":"getSourceTypeInfo","params":{"protocol":"1.0"}}' \
  '{"jsonrpc":"2.0","id":2,"method":"setOptions","params":{"server":null}}' \
  '{"jsonrpc":"2.0","id":3,"method":"getItems","params":{"parent_id":null}}' \
  | (./source-type; true)
```

Lines that start with `dlna:` are the log, on stderr. See
[docs/development.md](docs/development.md) for testing inside Orbuzo, against a real media server,
and for the project layout. Contributions are welcome: please read
[CONTRIBUTING.md](CONTRIBUTING.md) first.

## Documentation

- [docs/architecture.md](docs/architecture.md) explains how the plugin works and how the Orbuzo
  protocol maps onto UPnP.
- [docs/development.md](docs/development.md) covers building, testing and debugging.
- [docs/servers.md](docs/servers.md) lists media server compatibility and known quirks.
- [docs/releasing.md](docs/releasing.md) explains how a release is made and published to the
  Orbuzo plugin list.
- The Orbuzo developer docs at
  [orbuzo.ai/docs/developers](https://orbuzo.ai/docs/developers) describe how plugins work and the
  full protocol reference.

## License

[MIT](LICENSE)
