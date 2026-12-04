# Changelog

All notable changes to this plugin are documented here. The format is based on
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the plugin uses
[semantic versioning](https://semver.org/).

## [Unreleased]

## [0.0.1] - 2026-12-04

### Added

- First version, for Orbuzo source protocol 1.0.
- Discovery of DLNA/UPnP media servers with SSDP on every network interface, plus unicast search
  to a typed address, and setup by description URL.
- Browsing with paging, which leaves out photos and other files Orbuzo can't use.
- Title search on servers that support ContentDirectory search.
- Subtitle tracks from subtitle `<res>` elements and `sec:CaptionInfoEx`.
- Downloads that prefer audio-only and original files, stream straight into Orbuzo's sink, report
  progress, and support cancellation.

[Unreleased]: https://github.com/orbuzo-ai/orbuzo-dlna/compare/v0.0.1...HEAD
[0.0.1]: https://github.com/orbuzo-ai/orbuzo-dlna/releases/tag/v0.0.1
