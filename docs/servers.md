# Media server compatibility

DLNA servers all follow the same standard, but each one bends it a little. This page records
what has been tested and what to watch for. If you try the plugin with a server, please add what
you found in a pull request, or
[open an issue](https://github.com/orbuzo-ai/orbuzo-dlna/issues/new/choose).

## Status

| Server | Browse | Search | Subtitles | Notes |
|---|---|---|---|---|
| Fake server in the test suite | ✅ | ✅ | ✅ | Covers paging, filtering, search, both subtitle styles, downloads, cancellation. |
| MiniDLNA / ReadyMedia | not yet verified | not yet verified | not yet verified | |
| Gerbera | not yet verified | not yet verified | not yet verified | |
| Jellyfin (DLNA plugin) | not yet verified | not yet verified | not yet verified | |
| Plex Media Server (DLNA) | not yet verified | not yet verified | not yet verified | |
| Serviio | not yet verified | not yet verified | not yet verified | |
| Synology Media Server | not yet verified | not yet verified | not yet verified | |
| Windows Media Player sharing | not yet verified | not yet verified | not yet verified | |

"Not yet verified" means nobody has tried this version against that server, not that it fails.

## What to check

1. **Discovery**: does the server show up with the setting left empty? With its name? With its
   IP address?
2. **Browse**: do folders and files appear as on a TV? Are photos left out?
3. **Paging**: does a folder with more than 200 files list completely?
4. **Search**: does a title search find files, or say the server can't search?
5. **Subtitles**: does a video with an `.srt` beside it show the CC mark, and import its text?
6. **Download**: does an import finish, with the right file type? For a video, did it take the
   audio-only version when the server offers one?
7. **Stable ids**: after the server rescans its library, are already-imported files still marked
   as imported?

## Known server behaviours

These come from the servers' documentation and source code. They are what to look for when
testing:

- **MiniDLNA** answers search for `dc:title` and `upnp:class`. It links an `.srt` or `.smi` file
  with the same name as a video, but some versions only send `sec:CaptionInfoEx` to clients they
  recognise as Samsung TVs. Its description is at `http://<address>:8200/rootDesc.xml`. Object
  ids look like `64$1$3`, and stay stable while its database is kept.
- **Gerbera** has a database id for each object. A full rescan can renumber them.
- **Plex** and **Jellyfin** offer several `<res>` per item, including transcoded versions marked
  `DLNA.ORG_CI=1`. The plugin prefers an original audio file, then an original video, then a
  transcode.
- **Some NAS firmware** puts the media server in an *embedded* device under a root device of
  another type. The plugin looks through embedded devices.
- **Older or embedded servers** may send `&nbsp;` or Latin-1 text, or report `TotalMatches` as 0.
  The plugin tolerates all three.
