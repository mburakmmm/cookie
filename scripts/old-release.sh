#!/usr/bin/env bash
# The boot image of the previous release, for the A/B update test (M08H).
# Usage: old-release.sh OUT -> writes the image to OUT and prints where it
# came from: the signed package in dist/ (verified with the release key),
# or, without one (CI), a build of the release commit in a worktree under
# build/old-<version> (kept for the next run; OLD_FROM_SOURCE=1 forces it).
. "$(dirname "$0")/common.sh"
out="${1:?usage: old-release.sh OUT}"
version=0.1.1 commit=8fc046eadc5ff60d6f36913ed80eb8e46cbf14b9
tar="$ROOT/dist/cookie-kernel-$version-arm64.tar"
if [ -f "$tar" ] && [ "${OLD_FROM_SOURCE:-0}" != 1 ]; then
  ( cd "$ROOT" && GOOS= GOARCH= CGO_ENABLED=0 go run ./cmd/cookie-release verify -pub keys/cookie-release.pub "$tar" ) >&2
  tar -xOf "$tar" "cookie-kernel-$version-arm64/Image" > "$out"
  echo "$version, the signed release package"
  exit 0
fi
wt="$BUILD/old-$version"
if [ ! -f "$wt/build/cookie-m00.img" ]; then
  git -C "$ROOT" cat-file -e "$commit^{commit}" 2>/dev/null || git -C "$ROOT" fetch -q --depth 1 origin "$commit"
  git -C "$ROOT" worktree prune
  git -C "$ROOT" worktree add -q --force --detach "$wt" "$commit"
  ln -sfn "$ROOT/.toolchain" "$wt/.toolchain"
  mkdir -p "$wt/build"; cp -R "$BUILD/alpine" "$wt/build/"
  "$wt/scripts/build.sh" >&2
fi
cp "$wt/build/cookie-m00.img" "$out"
echo "$version, built from commit ${commit:0:12}"
