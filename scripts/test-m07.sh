#!/usr/bin/env bash
# M07 gate (ROADMAP GATE 7): the Alpine 3.21 aarch64 base system.
#   - a fresh disk (scripts/mkalpinedisk.sh: pinned minirootfs + a local
#     copy of the official signed repository) booted twice: stage 1 in the
#     initramfs mounts it and switch_root's to it; boot 1 installs bash,
#     python3, curl and openssl with apk; boot 2 checks they persisted.
#     e2fsck -fn after every boot.
#   - scenarios (tests/m07/disk/cookie/tests): Alpine identity, file locks,
#     apk, bash, python3, curl + TLS (local and host peer), Go static/cgo,
#     persistence, accounts/permissions, interactive bash with job control
#   - Linux 6.12 differential: the same disk, initramfs and network, two
#     boots, compared boot by boot
#   - HVF secondary profile when available
# Raw logs: artifacts/logs/m07-<stamp>/. Env: RUNS (sequences per CPU
# profile, default 1), tier knobs in scripts/gatelib.sh.
. "$(dirname "$0")/common.sh"
. "$ROOT/scripts/gatelib.sh"
runs="${RUNS:-1}"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"
out="$ROOT/artifacts/logs/m07-$stamp"
mkdir -p "$out"
[ -f "$BUILD/cookie-m00.img" ] || { echo "no image; run scripts/build.sh" >&2; exit 1; }
cp "$BUILD/cookie-m00.manifest.json" "$out/"
( cd "$BUILD" && shasum -a 256 cookie-m00.img kernel-m00.elf boot.elf m07/alpine-root.tar ) > "$out/sha256.txt"
cp "$ROOT/tests/m07/packages.lock" "$out/"
"$ROOT/scripts/env-record.sh" "$out/env.txt" >/dev/null
tier_note "$out/env.txt"
E2="${E2FSPROGS:-/opt/homebrew/opt/e2fsprogs/sbin}"
export NETFWD=",guestfwd=tcp:10.0.2.100:80-cmd:$ROOT/tests/m07/host-peer.sh"
feed="$ROOT/tests/m07/feed.txt"
nscen=$(ls "$ROOT"/tests/m07/disk/cookie/tests/[0-9][0-9]-*.sh | wc -l | tr -d ' ')

pass=0; fail=0; skip=0
summary="$out/summary.txt"; : > "$summary"
record() { echo "$1" | tee -a "$summary"; }

check_boot() { # log boot -> "" or why
  local log=$1 b=$2 rc
  rc=$(cat "${log%.log}.rc" 2>/dev/null)
  [ "$rc" = 0 ] || { echo "qemu exit status $rc (124 = timeout)"; return; }
  local ok; ok=$(tr -d '\r' < "$log" | grep -c '^== STATUS .* status=0$')
  [ "$ok" = "$nscen" ] || { echo "$ok/$nscen scenarios with status 0"; return; }
  local t; t=$(tr -d '\r' < "$log")
  grep -q '^== BOOT '"$b"'$' <<<"$t" || { echo "not boot $b of the disk"; return; }
  grep -qE '== (ROOT MOUNT|REMOUNT RO) FAILED|^MISSING: |Traceback' <<<"$t" && { echo "a check failed"; return; }
  for p in bash python3 curl openssl; do grep -q "^installed: $p$" <<<"$t" || { echo "$p not installed"; return; }; done
  grep -q '^interactive bash exit=3$' <<<"$t" || { echo "interactive bash did not finish"; return; }
  grep -qF "init-poweroff          PASS" "$log" || { echo "no clean poweroff"; return; }
  grep -qF "COOKIE-M00 RESULT: PASS" "$log" || echo "kernel result not PASS"
}

# sequence NAME [env...]: two boots of one fresh disk, fsck after each.
sequence() {
  local name=$1; shift
  local img="$out/$name.img" why="" b
  "$ROOT/scripts/mkalpinedisk.sh" "$img" >/dev/null
  for b in 1 2; do
    local t0=$SECONDS
    env TIMEOUT="${TIMEOUT:-900}" FEED="$feed" DISK="$img" NET=1 RNG=1 "$@" LOG="$out/$name-b$b.log" "$ROOT/scripts/run.sh" m07 >/dev/null 2>&1 && rc=0 || rc=$? # (set -e: a timeout is a result)
    echo $rc > "$out/$name-b$b.rc"
    echo "$name-b$b wall $((SECONDS - t0))s (whole QEMU run)" >> "$out/timing.txt"
    why=$(check_boot "$out/$name-b$b.log" $b)
    [ -n "$why" ] && { echo "boot $b: $why" > "$out/$name.result"; rm -f "$img"; return; }
    if ! LC_ALL=C "$E2/e2fsck" -fn "$img" > "$out/$name-b$b.fsck" 2>&1; then
      echo "boot $b: e2fsck reports errors" > "$out/$name.result"; rm -f "$img"; return
    fi
  done
  echo ok > "$out/$name.result"
  rm -f "$img"
}

result() { # name label
  local r; r=$(cat "$out/$1.result" 2>/dev/null || echo "did not run")
  if [ "$r" = ok ]; then pass=$((pass+1)); record "PASS $2"; else fail=$((fail+1)); record "FAIL $2: $r"; fi
}

# Linux 6.12 reference: two boots on its own fresh disk.
reference() {
local ref="$out/linux.img" okref=1 b t0 l
"$ROOT/scripts/mkalpinedisk.sh" "$ref" >/dev/null
for b in 1 2; do
  t0=$SECONDS
  if l=$(FEED="$feed" DISK="$ref" NET=1 "$ROOT/scripts/linux-ref.sh" m07 2>>"$out/linux-ref.err"); then
    cp "$l" "$out/linux-6.12-b$b.log"
    echo "linux-6.12-b$b wall $((SECONDS - t0))s (whole QEMU run)" >> "$out/timing.txt"
    LC_ALL=C "$E2/e2fsck" -fn "$ref" > "$out/linux-b$b.fsck" 2>&1 || okref=0
  else okref=0; fi
done
rm -f "$ref"
echo $okref > "$out/linux.ok"
}

# Alpine's own boot (separate profile): on a disk after its install boot,
# /cookie/use-openrc makes stage 1 switch_root to /sbin/init (BusyBox init,
# /etc/inittab, OpenRC sysinit/boot/default; the local service reports and
# powers off). Compared with Linux 6.12 from the OpenRC banner to poweroff,
# the kernel release in the banner normalised.
openrc_boot() { # img log kernel(cookie|linux)
  "$E2/debugfs" -w -R "write /dev/null /cookie/use-openrc" "$1" >/dev/null 2>&1
  if [ "$3" = linux ]; then
    local l; l=$(DISK="$1" NET=1 "$ROOT/scripts/linux-ref.sh" m07 2>>"$out/linux-ref.err") && cp "$l" "$2"
  else
    TIMEOUT=300 DISK="$1" NET=1 RNG=1 SMP=2 LOG="$2" "$ROOT/scripts/run.sh" m07 >/dev/null 2>&1 || true
  fi
}
openrc_text() { tr -d '\r' < "$1" | sed -n '/OpenRC .* is starting up/,/Requesting system poweroff/p' | sed -E 's/starting up Linux [^ ]+/starting up Linux <release>/'; }
openrc() { # cookie|linux: the install boot, then the OpenRC boot
  local k=$1 img l rc=0
  img="$out/openrc-$k.img"; "$ROOT/scripts/mkalpinedisk.sh" "$img" >/dev/null
  if [ $k = linux ]; then l=$(FEED="$feed" DISK="$img" NET=1 "$ROOT/scripts/linux-ref.sh" m07 2>>"$out/linux-ref.err") && cp "$l" "$out/openrc-$k-install.log"
  else env TIMEOUT=900 FEED="$feed" DISK="$img" NET=1 RNG=1 SMP=2 LOG="$out/openrc-$k-install.log" "$ROOT/scripts/run.sh" m07 >/dev/null 2>&1; fi
  openrc_boot "$img" "$out/openrc-$k.log" $k
  LC_ALL=C "$E2/e2fsck" -fn "$img" > "$out/openrc-$k.fsck" 2>&1 || rc=$?; echo $rc > "$out/openrc-$k.fsckrc"
  rm -f "$img"
}

# The reference and the OpenRC boots have disks of their own: beside the
# sequences where there are CPUs for it.
aside reference; aside openrc cookie; aside openrc linux
names=()
for cpus in $CPU_PROFILES; do
  for i in $(seq 1 "$runs"); do spawn sequence "m07-smp$cpus-$i" SMP=$cpus; names+=( "m07-smp$cpus-$i" ); done
done
settle
for n in "${names[@]}"; do result "$n" "$n (2 boots: apk install, then persisted; e2fsck clean after each)"; done

together

diffsrc="m07-smp2-1"; [ -f "$out/$diffsrc-b1.log" ] || diffsrc=$(basename "$(ls "$out"/m07-smp*-1-b1.log | head -1)" -b1.log)
d=0; lines=0; okref=$(cat "$out/linux.ok" 2>/dev/null || echo 0)
for b in 1 2; do
  if python3 -I "$ROOT/scripts/diff-linux.py" "$out/$diffsrc-b$b.log" "$out/linux-6.12-b$b.log" > "$out/diff-linux-b$b.txt"; then :; else d=$((d+1)); fi
  n=$(tail -1 "$out/diff-linux-b$b.txt" | grep -oE 'compared_lines=[0-9]+' | cut -d= -f2); lines=$((lines + ${n:-0}))
done
if [ $okref = 1 ] && [ $d = 0 ]; then pass=$((pass+1)); record "PASS linux-differential (2 boots, $lines lines, 0 differences; Linux e2fsck clean)"
else fail=$((fail+1)); record "FAIL linux-differential: $d boots differ, reference ok=$okref"; fi

openrc_text "$out/openrc-cookie.log" > "$out/openrc-cookie.txt"; openrc_text "$out/openrc-linux.log" > "$out/openrc-linux.txt"
if [ -s "$out/openrc-cookie.txt" ] && grep -q '^== OPENRC END' "$out/openrc-cookie.txt" && diff "$out/openrc-cookie.txt" "$out/openrc-linux.txt" > "$out/openrc-diff.txt" &&
   [ "$(cat "$out/openrc-cookie.fsckrc")" = 0 ] && [ "$(cat "$out/openrc-linux.fsckrc")" = 0 ]; then
  pass=$((pass+1)); record "PASS openrc-boot (Alpine /sbin/init + OpenRC, $(wc -l < "$out/openrc-cookie.txt" | tr -d ' ') lines identical to Linux 6.12; e2fsck clean)"
else fail=$((fail+1)); record "FAIL openrc-boot (see openrc-diff.txt)"; fi

# Time per boot (informational; performance is M07.5).
for f in "$out"/m07-smp*-b*.log; do
  [ -f "$f" ] && echo "$(basename "$f" .log) $(grep -oE 'PASS reboot cmd=[^ ]+ after [0-9hms.]+' "$f" | grep -oE 'after [0-9hms.]+' | head -1) (kernel start to poweroff)" >> "$out/timing.txt"
done

if [ "$HVF_PROFILE" = 1 ] && hvf_available; then
  sequence hvf-smp2 ACCEL=hvf CPU=host SMP=2
  r=$(cat "$out/hvf-smp2.result"); [ "$r" = ok ] && record "PASS hvf-secondary-smp2 (separate profile)" || record "FAIL hvf-secondary-smp2 (separate profile): $r"
else
  skip=$((skip+1)); record "SKIP hvf-secondary (Hypervisor.framework unavailable or disabled)"
fi

settle
record "TOTAL pass=$pass fail=$fail skip=$skip logs=$out"
[ $fail = 0 ]
