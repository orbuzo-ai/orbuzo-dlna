# Releasing

Orbuzo finds plugins by searching GitHub for repositories with the topic `orbuzo-source-plugin`.
It offers the **latest full release** of each one. There is no store and no review: a release on
this repository is published to every Orbuzo user who opens **Sources › Plugins… › Find**.

## What a release must contain

Each release, tagged `vX.Y.Z`, has these files attached:

| File | What it is |
|---|---|
| `orbuzo-dlna_X.Y.Z_windows_amd64.zip` | `source-type.exe`, `LICENSE`, `README.md` |
| `orbuzo-dlna_X.Y.Z_windows_arm64.zip` | the same, for Windows on ARM |
| `orbuzo-dlna_X.Y.Z_darwin_universal.zip` | `source-type` (Apple silicon + Intel, signed), `LICENSE`, `README.md` |
| `orbuzo-source-plugin.json` | the manifest: id, name, version, protocol, and each zip's SHA-256 |

Orbuzo refuses a release if:

- the manifest is missing or wrong, or its `version` isn't the tag without the `v`;
- a zip's SHA-256 doesn't match the manifest;
- the program, once started, reports an `about.id` other than `orbuzo.dlna`, or a
  `versions.source_type` other than the manifest's version.

Drafts and pre-releases are ignored.

The release workflow handles all of this. **Never edit release files by hand.**

## Versioning

[Semantic versioning](https://semver.org/):

- **Patch** (`1.0.1`): fixes.
- **Minor** (`1.1.0`): new abilities, such as a new option or a new subtitle format.
- **Major** (`2.0.0`): a change that breaks sources users already set up, such as a removed
  option or a change to item ids. Avoid this. Changing item ids makes Orbuzo forget what users
  already imported.

The **id `orbuzo.dlna` never changes.** Sources are linked to it.

Never publish a lower version as the latest: Orbuzo never offers a downgrade.

## Making a release

1. Make sure `main` is green in CI.
2. Move the `Unreleased` section of [CHANGELOG.md](../CHANGELOG.md) under the new version and
   date, and merge that.
3. Tag and push:

   ```sh
   git tag -a v1.2.0 -m "v1.2.0"
   git push origin v1.2.0
   ```

4. The [release workflow](../.github/workflows/release.yml) runs on the tag. It:
   - runs the tests;
   - builds Windows amd64 and arm64, and both Mac builds, joined with `lipo` into one universal
     program and signed;
   - zips each build with `LICENSE` and `README.md`;
   - writes `orbuzo-source-plugin.json` with each zip's SHA-256;
   - starts each Windows and Mac build it can run and checks that it reports the right id and
     version;
   - adds a [build provenance attestation](https://docs.github.com/actions/security-guides/using-artifact-attestations-to-establish-provenance-for-builds),
     so Orbuzo can show the zips were built by this repository's workflow;
   - publishes the GitHub release.
5. In Orbuzo, choose **Refresh** under **Find**. GitHub's search can take a few minutes to see a
   new release.

## Mac signing

Apple silicon runs only signed programs. Without secrets, the workflow signs ad hoc
(`codesign --sign -`). That is enough for an install from inside Orbuzo, which removes the
quarantine mark.

With a Developer ID, the program also starts when someone downloads the zip in a browser and
copies it by hand. To enable that, add these repository secrets, and the workflow signs with the
hardened runtime and notarizes:

| Secret | Value |
|---|---|
| `MACOS_CERTIFICATE_P12` | the Developer ID Application certificate and key, `.p12`, base64 |
| `MACOS_CERTIFICATE_PASSWORD` | its password |
| `MACOS_SIGNING_IDENTITY` | `Developer ID Application: … (TEAMID)` |
| `APPLE_ID`, `APPLE_TEAM_ID`, `APPLE_APP_PASSWORD` | for `notarytool` |

## Testing a release candidate

Before tagging, build the zips locally or download them from a workflow run, then install one in
Orbuzo with **Install from this computer › Install from a file…**. This runs the same checks as an
install from GitHub.

## If something goes wrong

- **A broken release is live**: publish a fixed patch release. Don't delete the bad one, because
  installs that came from it remember it. If it must go, mark it as a pre-release, so Orbuzo stops
  offering it.
- **The repository moves or is renamed**: renaming is safe. Orbuzo follows the repository's
  numeric id. Transferring it to another owner stops automatic update offers until users accept
  the new owner.
