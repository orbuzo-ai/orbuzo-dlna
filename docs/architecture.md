# Architecture

This document explains how the DLNA plugin works, and why it is built the way it is. It assumes
you know what the Orbuzo source protocol is. If not, read
[How plugins work](https://orbuzo.ai/docs/developers) first.

- [The big picture](#the-big-picture)
- [Code layout](#code-layout)
- [The JSON-RPC layer](#the-json-rpc-layer)
- [Finding servers](#finding-servers)
- [Item ids and the tree](#item-ids-and-the-tree)
- [Listing and paging](#listing-and-paging)
- [Search](#search)
- [Choosing what to download](#choosing-what-to-download)
- [Subtitles](#subtitles)
- [Downloads](#downloads)
- [Health and errors](#health-and-errors)
- [Security](#security)
- [What it does not do, and why](#what-it-does-not-do-and-why)

## The big picture

```text
 Orbuzo Desktop (host)                      this plugin                         your network
┌────────────────────┐  JSON-RPC, stdio  ┌───────────────────────┐  SSDP (UDP multicast)  ┌──────────────┐
│ starts one process ├──────────────────►│ jsonrpc  ─►  plugin   ├───────────────────────►│ media server │
│ per source         │◄──────────────────┤              │        │  SOAP over HTTP        │ (NAS, …)     │
│                    │                   │              ▼        ├───────────────────────►│              │
│  one-time sink on  │  HTTP PUT bytes   │            upnp       │  HTTP GET media        │              │
│  127.0.0.1         │◄──────────────────┤                       │◄───────────────────────┤              │
└────────────────────┘                   └───────────────────────┘                        └──────────────┘
```

Orbuzo starts the program (`source-type.exe` or `source-type`) once per source the user set up,
and talks to it over stdin and stdout. The plugin is a **UPnP control point**. It finds media
servers, asks their ContentDirectory service what they hold, and downloads files over HTTP when
Orbuzo asks. Downloaded bytes go straight to Orbuzo through a one-time HTTP address on
`127.0.0.1` (the *sink*). The plugin never touches the disk.

| Orbuzo asks | The plugin does |
|---|---|
| `getSourceTypeInfo` | Answers from constants: its id, version, and the one "Media server" option. |
| `setOptions` | Runs discovery once, to check a matching server answers. |
| `getItems` | At the top, lists servers (or one server's top folders). Below, ContentDirectory `Browse` with `BrowseDirectChildren`. |
| `getItem` | `Browse` with `BrowseMetadata`. |
| `search` | ContentDirectory `Search` on each server that supports it. |
| `getCaptions` | Reads subtitle links from the item's DIDL-Lite. |
| `download` | `GET`s the chosen `<res>` from the server and streams it into the sink with one `PUT`. |
| `ping` | Returns the current status. |
| `shutdown` | Answers. The host then closes stdin and the program exits with code 0. |

## Code layout

```text
main.go                    wires stdin/stdout to the plugin; sets the version at build time
internal/jsonrpc/          JSON-RPC 2.0 over a line stream: reader loop, cancellation, writes
internal/protocol/         the Orbuzo protocol's types as Go structs
internal/upnp/             a minimal UPnP control point
  ssdp.go                    M-SEARCH on every interface, parsing answers
  description.go             device descriptions, finding the ContentDirectory service
  contentdirectory.go        SOAP calls: Browse, Search, GetSearchCapabilities
  didl.go                    DIDL-Lite parsing, protocolInfo, durations
internal/plugin/           the protocol mapped onto UPnP
  plugin.go                  dispatch, setup, status, notifications
  servers.go                 discovery cache and the "Media server" filter
  items.go                   ids, tree, listing, paging, search, error mapping
  media.go                   choosing resources, subtitle tracks, file names
  download.go                getCaptions and download: GET from the server, PUT to the sink
```

`internal/upnp` knows nothing about Orbuzo, and `internal/jsonrpc` knows nothing about UPnP. Only
`internal/plugin` sees both.

The only dependency outside the standard library is
[`golang.org/x/net/ipv4`](https://pkg.go.dev/golang.org/x/net/ipv4), which picks the network
interface a multicast packet goes out on.

## The JSON-RPC layer

`internal/jsonrpc` is about 250 lines, written to be read and ported. It does four things:

1. **A reader loop that never blocks on a handler.** Each request runs in its own goroutine,
   because Orbuzo may send a new request before the last one is answered.
2. **A lock around writes**, so two answers never interleave on one line.
3. **A table of requests in progress**, so `$/cancelRequest` can cancel the right one's
   `context.Context`.
4. **An exit at end of input.** When Orbuzo closes stdin (after `shutdown`, or because it is
   gone) `Serve` cancels every running handler, waits for them, and returns.

Handlers return either a result or an error. A `*jsonrpc.Error` goes to Orbuzo as it is, and its
message is shown to the user. Any other error is logged, and Orbuzo gets a generic sentence, so
Go error text, URLs or file names never reach the user's screen. A result over the protocol's
1 MiB line limit becomes an error instead of a line that would get the process killed.

## Finding servers

Discovery is SSDP: an HTTP-like `M-SEARCH` request sent over UDP to `239.255.255.250:1900`,
which every UPnP device listens to. Each media server answers with a `LOCATION`, the URL of its
device description XML.

- **Every interface.** A laptop often has Wi-Fi, Ethernet, a VPN, and virtual adapters for
  Hyper-V, WSL or Docker. The default route often leads to the wrong one. The plugin sends the
  search on every interface that is up, supports multicast and has an IPv4 address. Then it
  sends once more on whatever the system picks.
- **Twice.** UDP can drop packets, so the search is sent again 300 ms later.
- **Unicast too.** If the user typed an IP address or host name, the search is also sent straight
  to that address, port 1900 (UPnP Device Architecture 1.1). This reaches servers that multicast
  doesn't.
- **No discovery at all**, if the user typed the description URL itself.
- **No listening socket.** The search uses one UDP socket on an ephemeral port, open for the
  2 seconds it waits for answers. Answers to it arrive as replies to our own traffic.

Then the plugin fetches every description at once (`internal/upnp/description.go`). It looks for
a device, root or embedded, with a `ContentDirectory` service, and resolves its `controlURL`
against `URLBase` or the description's own URL. A device without one is not a media server and is
skipped.

The results are cached in a `directory` (`internal/plugin/servers.go`). The top of the source
runs discovery again when the cache is over 30 seconds old or empty. An item whose server is not
in the cache triggers a discovery too, because the process may have just started, or the server
may have a new IP address. A server that stops answering is dropped from the cache, so the next
request looks for it again. Only one discovery runs at a time. Requests that arrive during one
wait and share its result.

## Item ids and the tree

Every item id is

```text
<server UDN>|<ContentDirectory object id>
uuid:4d696e69-444c-164e-9d41-b827eb96c6c2|64$1$3
```

- The **UDN** is the server's own unique, permanent device id. The **object id** is the server's
  own id for the folder or file. Neither depends on the server's IP address, the plugin's
  settings, or titles, so ids stay stable across restarts. That matters, because Orbuzo uses ids
  to remember what it has already imported.
- A server's top container always has object id `0`, so a server itself is `<UDN>|0`.
- UDNs never contain `|`. Object ids may, so the id is split at the first `|`.

How stable an object id is depends on the server. Most keep them across rescans. Some rebuild
their database and renumber everything. See [servers.md](servers.md).

The shape of the tree depends on the **Media server** setting:

- **Empty**: the top of the source lists the servers, each as a folder (`<UDN>|0`). Their
  children have `parent_id` = `<UDN>|0`.
- **One server named**: that server's top folders are the top of the source (`parent_id` null).
  Ids are the same in both shapes. Only the parent of top-level folders differs.

## Listing and paging

`getItems` maps onto `Browse(ObjectID, BrowseDirectChildren, StartingIndex, RequestedCount)`. The
cursor Orbuzo passes back is the server's `StartingIndex`, as a decimal string.

The plugin leaves out what Orbuzo cannot use, such as photos and playlists. So one Browse can
return fewer usable items than asked for. To keep pages full, `getItems` keeps browsing until it
has `limit` items, or the folder ends, or it has spent 10 seconds. It always asks for only as many
as it still needs, so a page never goes over `limit`. A server that reports `TotalMatches` as 0
(allowed when it doesn't know) is assumed to have more while it keeps returning full pages.

Folders don't carry `items_count`. The server's `childCount` counts photos too, so it would
disagree with what Orbuzo shows. The protocol prefers no value to a wrong one.

Files carry the `stt` cap (they have sound to transcribe) and `cc` when the server lists
subtitles. They also carry the original file's type and size, and the duration from any `<res>`
that has one.

## Search

The plugin declares the `search` feature. Features are fixed per plugin, but not every server can
search, so:

1. It calls `GetSearchCapabilities` on each server.
2. A server that can search `dc:title` (or `*`) gets
   `(upnp:class derivedfrom "object.item.audioItem" or upnp:class derivedfrom "object.item.videoItem") and dc:title contains "<query>"`.
   If it can't search by `upnp:class`, it gets the title part only. The query is escaped as the
   ContentDirectory grammar requires, so any text is safe.
3. Servers that cannot search are skipped. If none can, the answer is an error with a plain
   sentence, so Orbuzo tells the user to browse instead.

With several servers, results come server by server. The cursor is `<server index>:<starting
index>`. One server failing doesn't hide the others' results. Search queries are never logged.

## Choosing what to download

An item can have several `<res>` elements: the original file, versions the server transcodes on
the fly, thumbnails, subtitles. `bestMedia` in `internal/plugin/media.go` picks one:

1. Only `http-get` resources with an audio or video MIME type, at an allowed address (see
   [Security](#security)).
2. **Audio before video.** Orbuzo needs speech, not pictures, and an audio stream is much
   smaller.
3. **Original before transcoded.** A resource with `DLNA.ORG_CI=1` is made on the fly. That can be
   slow, and its size is usually unknown.
4. **Smaller before larger**, and a known size before an unknown one.

## Subtitles

Servers link subtitles in two ways, and the plugin reads both:

- a `<res>` with a subtitle MIME type, such as `http-get:*:text/srt:*`;
- Samsung's `<sec:CaptionInfoEx sec:type="srt">` (and `sec:CaptionInfo`), which MiniDLNA, Serviio
  and others send.

Only text formats the protocol knows are offered: SRT, WebVTT, ASS, SSA, TTML and DFXP. Image
subtitles and SAMI are left out. Links are de-duplicated by URL. Track ids are `<format>-<n>`,
numbered in the server's order, so they are the same on every call. The language comes from the
file name when it follows the usual `Name.en.srt` pattern, and is otherwise left unknown.

## Downloads

`download` (`internal/plugin/download.go`):

1. Refuses a sink that is not `http://127.0.0.1` or `http://[::1]`, and any sink kind but `http`.
2. Fetches the item's metadata again, because resource URLs can change between listing and
   download.
3. `GET`s the chosen resource. It has no overall timeout, because a recording can be gigabytes,
   but connecting is limited to 10 seconds and waiting for headers to 30.
4. Streams the response body straight into one `PUT` to the sink, with the server's
   `Content-Length` when it is known. Nothing is buffered on disk or in memory.
5. Sends a `progress` notification every second, with a percentage when the size is known. These
   also keep the download alive in Orbuzo, which gives up after 60 seconds of silence.
6. Gives up if the server sends nothing for 45 seconds.
7. Answers `download` only after the sink said `201`.

Cancellation runs through `context.Context`. `$/cancelRequest` cancels the request's context,
which aborts both the GET and the PUT, and the answer is `-32800`.

## Health and errors

The plugin tracks the source's status (`ready` or `unavailable`) and sends `statusChanged` only
when it changes. So Orbuzo shows "not answering" while a server is off, and clears it when the
next request succeeds.

| What went wrong | Code | Example message |
|---|---|---|
| Not set up yet | `-32005` | This source has not been set up yet. |
| No servers found, or the server stopped answering | `-32004` | The media server is not answering. Orbuzo will try again shortly. |
| UPnP error 701/710 (no such object) | `-32002` | This item is no longer on the media server. |
| Other UPnP errors, unreadable answers, nothing downloadable | `-32003` | The media server refused this request. |
| Cancelled | `-32800` | Cancelled. |

Messages are plain sentences, because Orbuzo shows them to the user. Details go to stderr, and
URLs in logged errors are cut to the host (`redact` in `servers.go`), because a media file's URL
often contains its title.

## Security

The plugin runs with the user's rights. Today Orbuzo does not sandbox plugins, so the plugin
holds itself to these rules:

- **No files, no paths.** It never opens a file. Downloads go to the sink.
- **No listening sockets.** Nothing on the network can connect to it.
- **Sinks on loopback only.** A file is never sent anywhere but `127.0.0.1` / `[::1]`.
- **No fetching from this computer on a server's say-so.** A media server's answer is untrusted
  input. Without a check, a hostile device on the network could list a "file" at
  `http://127.0.0.1:<port>/…`, and the plugin would fetch a local service's data and hand it to
  Orbuzo. So resource and subtitle URLs on loopback, link-local or unspecified addresses, or
  `localhost`, are ignored, unless the media server itself is on that host. Only `http` and
  `https` URLs are used. Redirects are not followed.
- **Size limits on everything parsed.** Device descriptions up to 1 MiB, SOAP answers up to
  16 MiB, SSDP packets up to 8 KiB. The XML decoder is non-strict (real devices send `&nbsp;` and
  Latin-1), but it never expands external entities: Go's `encoding/xml` does not support them.
- **Nothing secret in logs**: no sink addresses or tokens, no search queries, no option values,
  no full media URLs.

## What it does not do, and why

- **No `watch` feature.** Live updates would need GENA event subscriptions, which need an HTTP
  server listening for the media server's callbacks. That would open a port and trigger firewall
  prompts. Polling `SystemUpdateID` could be added later, without a listening socket.
- **No renderer control or playback.** Protocol 1.0 lists and downloads. It has no concept of
  playing something on a TV.
- **No sign-in.** DLNA has no authentication, so there is no `password` option.
- **No IPv6 discovery.** SSDP over IPv6 (`ff02::c`) is rare in home media servers. IPv6
  description URLs typed by hand do work.
