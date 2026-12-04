# Security policy

## Reporting a vulnerability

Please **do not open a public issue** for a security problem.

Report it privately through GitHub:
[Report a vulnerability](https://github.com/orbuzo-ai/orbuzo-dlna/security/advisories/new). We aim
to acknowledge reports within a few working days, and will keep you updated until it is fixed.

Please include what an attacker can do, what they need (for example, a device on the same
network), and steps to reproduce.

## Supported versions

Only the latest release gets security fixes. Orbuzo offers every user the update.

## What this plugin defends against

The plugin treats everything a media server sends as untrusted. Within scope:

- a device on the local network making the plugin fetch data from the user's own computer, or
  send data anywhere but Orbuzo's loopback sink;
- crashes, hangs or runaway memory use caused by malformed SSDP, XML or HTTP answers;
- secrets (sink addresses, tokens) or the user's search terms ending up in logs or error messages;
- the plugin reading or writing files on the user's computer.

See [docs/architecture.md#security](docs/architecture.md#security) for the measures in place.

Out of scope: the media server's own security (DLNA has no authentication: anyone on the network
can browse a DLNA server), and attacks that need control of the user's computer.
