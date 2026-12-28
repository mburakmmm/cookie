#!/usr/bin/env bash
# Pack a Cookie Kernel release from the current build (M08):
#   CHANNEL=nightly|testing|stable (default nightly)  KEY=<ssh key file>
# The version comes from VERSION, the commit and its time from git (the
# release's only timestamp, so packing is reproducible). testing and stable
# need a clean tree and KEY, a hardware security key (the Secure Enclave
# key ~/.ssh/cookie-release with SSH_SK_PROVIDER=/usr/lib/ssh-keychain.dylib,
# or a FIDO2 key; docs/RELEASE_KEYS.md): signing asks for Touch ID / a touch.
# nightly may be unsigned or signed with any ed25519 key. KEY must be
# outside the repository (cookie-release refuses otherwise); SSH_KEYGEN
# picks an ssh-keygen built with FIDO2 support. Output:
# dist/cookie-kernel-<version>-<arch>/ and dist/cookie-kernel-<version>-<arch>.tar.
# Verify with: build/cookie-release verify -pub keys/cookie-release.pub dist/<...>.tar
. "$(dirname "$0")/common.sh"
version=$(cat "$ROOT/VERSION")
channel="${CHANNEL:-nightly}"
commit=$(git -C "$ROOT" rev-parse HEAD)
date=$(git -C "$ROOT" log -1 --format=%ct)
dirty=false
[ -n "$(git -C "$ROOT" status --porcelain --untracked-files=no)" ] && dirty=true
[ "$channel" = nightly ] || "$ROOT/scripts/driver-versions.sh" # (each changed driver has a new version)
[ -f "$BUILD/release/cookie-m00.img" ] || { echo "release: no build (run make kernel)" >&2; exit 1; }
( cd "$ROOT" && GOOS= GOARCH= CGO_ENABLED=0 go build -o "$BUILD/cookie-release" ./cmd/cookie-release )
out="$ROOT/dist/cookie-kernel-$version-$ARCH"
rm -rf "$out" "$out.tar"; mkdir -p "$ROOT/dist"
args=(pack -build "$BUILD/release" -root "$ROOT" -version "$version" -channel "$channel" -commit "$commit" -source-date "$date" -out "$out")
[ "$dirty" = true ] && args+=(-dirty)
[ -n "${KEY:-}" ] && args+=(-key "$KEY")
"$BUILD/cookie-release" "${args[@]}"
