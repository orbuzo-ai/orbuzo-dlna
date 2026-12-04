#!/usr/bin/env bash
# Builds the release zips and the Orbuzo manifest into dist/.
#
#   scripts/package.sh 1.2.3
#
# Needs: go, zip, jq, and sha256sum or shasum. The Mac build also needs lipo and codesign, so it
# only runs on macOS; elsewhere it is skipped with a warning (CI releases are built on macOS).
#
# Signing the Mac program: with MACOS_SIGNING_IDENTITY set, it is signed with that identity and the
# hardened runtime; otherwise ad hoc, which is enough for installs from inside Orbuzo.
set -euo pipefail

VERSION="${1:?usage: scripts/package.sh <version, without v>}"
if ! [[ "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$ ]]; then
  echo "not a semver version: $VERSION" >&2
  exit 1
fi

# The plugin's identity. These must match internal/plugin/plugin.go.
ID="orbuzo.dlna"
NAME="DLNA media server"
PROTOCOL="1.0"
DESCRIPTION="Browse the DLNA and UPnP media servers on your own network, such as a NAS, MiniDLNA, Jellyfin or Plex, and import their recordings."
REPO="orbuzo-dlna"

cd "$(dirname "$0")/.."
LDFLAGS="-s -w -X main.version=$VERSION"
export CGO_ENABLED=0
rm -rf build dist
mkdir -p build dist

sha256() {
  if command -v sha256sum >/dev/null; then sha256sum "$1" | cut -d' ' -f1; else shasum -a 256 "$1" | cut -d' ' -f1; fi
}

# zipdir <dir> <zip name>: the directory's files at the top of the zip, no folder, no extra
# attributes, so the zip holds exactly what Orbuzo unpacks.
zipdir() {
  cp LICENSE README.md "$1/"
  (cd "$1" && zip -q -X -r "../../dist/$2" .)
}

builds='{}'
add_build() { # add_build <kind> <zip name>
  builds=$(jq --arg k "$1" --arg f "$2" --arg s "$(sha256 "dist/$2")" '. + {($k): {file: $f, sha256: $s}}' <<<"$builds")
}

for ARCH in amd64 arm64; do
  dir="build/windows-$ARCH"
  mkdir -p "$dir"
  GOOS=windows GOARCH=$ARCH go build -trimpath -ldflags "$LDFLAGS" -o "$dir/source-type.exe" .
  zip_name="${REPO}_${VERSION}_windows_${ARCH}.zip"
  zipdir "$dir" "$zip_name"
  add_build "windows-$ARCH" "$zip_name"
done

if command -v lipo >/dev/null && command -v codesign >/dev/null; then
  dir="build/darwin-universal"
  mkdir -p "$dir"
  GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "$LDFLAGS" -o build/source-type-arm64 .
  GOOS=darwin GOARCH=amd64 go build -trimpath -ldflags "$LDFLAGS" -o build/source-type-amd64 .
  lipo -create -output "$dir/source-type" build/source-type-arm64 build/source-type-amd64
  if [[ -n "${MACOS_SIGNING_IDENTITY:-}" ]]; then
    codesign --force --options runtime --timestamp --sign "$MACOS_SIGNING_IDENTITY" "$dir/source-type"
  else
    codesign --force --sign - "$dir/source-type"
  fi
  zip_name="${REPO}_${VERSION}_darwin_universal.zip"
  zipdir "$dir" "$zip_name"
  add_build "darwin-universal" "$zip_name"
else
  echo "warning: lipo/codesign not found; skipping the Mac build" >&2
fi

jq -n \
  --arg id "$ID" --arg name "$NAME" --arg version "$VERSION" --arg protocol "$PROTOCOL" \
  --arg description "$DESCRIPTION" --argjson builds "$builds" \
  '{schema: 1, id: $id, name: $name, version: $version, protocol: $protocol,
    description: $description, builds: $builds}' > dist/orbuzo-source-plugin.json

echo "dist/:"
ls -l dist
