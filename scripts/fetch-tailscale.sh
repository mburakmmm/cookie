#!/usr/bin/env bash
# The unmodified programs that scripts/m115ts.py runs: Tailscale and Headscale
# (a control server for it that runs on our own), both BSD-3-Clause, from their
# official places and locked by hash. Test input only: nothing of it is shipped.
# Result: $BUILD/tailscale/{tailscale,tailscaled,headscale}.
. "$(dirname "$0")/common.sh"
TS=1.106.6 HS=0.29.9
case $ARCH in
  arm64) ts=76acc25127c51ea02241030e996e986144d8b9e1097140bba84bd37853ed0c28 hs=06a6bd3a64847786bac16c1ee27a9fbd77e9bdeae2341c53b076e32acf30cea9 ;;
  amd64) ts=c5913f5e0ffe507759df6bdc318c6668b808dd798dd48ccdb085403c3b702eb7 hs=b40becb5d94675a05fa7ec11a5ccd0c5c92ecaf03aee80afd3b0c05ef1cfe746 ;;
esac
out="$BUILD/tailscale"
[ "$(cat "$out/version" 2>/dev/null)" = "$TS $HS" ] && { echo "$out"; exit 0; }
tmp="$(mktemp -d "$BUILD/tailscale.XXXXXX")"; trap 'rm -rf "${tmp:?}"' EXIT
get() { # URL FILE SHA256
  curl -fsSL --retry 3 -o "$tmp/$2" "$1"
  [ "$(shasum -a 256 "$tmp/$2" | cut -d' ' -f1)" = "$3" ] || { echo "fetch-tailscale: $2 is not what it was" >&2; exit 1; }
}
get "https://pkgs.tailscale.com/stable/tailscale_${TS}_$ARCH.tgz" ts.tgz $ts &
get "https://github.com/juanfont/headscale/releases/download/v$HS/headscale_${HS}_linux_$ARCH" headscale $hs
wait $!
tar -xzf "$tmp/ts.tgz" -C "$tmp" --strip-components 1 "tailscale_${TS}_$ARCH/tailscale" "tailscale_${TS}_$ARCH/tailscaled"
rm -f "$tmp/ts.tgz"; chmod 755 "$tmp"/*; echo "$TS $HS" > "$tmp/version"; chmod 755 "$tmp"
if [ -e "$out" ]; then rm -rf "${out:?}"; fi
mv "$tmp" "$out"; trap - EXIT; echo "$out"
