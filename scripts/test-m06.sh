#!/usr/bin/env bash
# M06 gate (ROADMAP GATE 6): persistent I/O and networking.
#   - a fresh ext2 image (scripts/mkdisk.sh) booted three times in a row
#     (tests/m06: stage 0 writes, 1 verifies and changes, 2 verifies), with
#     e2fsck -fn after every boot (clean shutdown => clean volume)
#   - networking in every boot: ifconfig/route, a host peer behind QEMU
#     guestfwd (cat echo, a banner), in-guest TCP server/client, DNS fixture
#     + musl resolver, AF_UNIX, negative cases
#   - Linux 6.12 differential: the same image, initramfs and netdev, three
#     boots, compared boot by boot
#   - one boot losing every 7th outbound TCP segment (net.drop=7)
#   - serialised TCG and HVF (separate) profiles
# Raw logs: artifacts/logs/m06-<stamp>/. Env: RUNS (sequences per CPU
# profile, default 3), tier knobs in scripts/gatelib.sh.
. "$(dirname "$0")/common.sh"
. "$ROOT/scripts/gatelib.sh"
runs="${RUNS:-3}"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"
out="$ROOT/artifacts/logs/m06-$stamp"
mkdir -p "$out"
[ -f "$BUILD/cookie-m00.img" ] || { echo "no image; run scripts/build.sh" >&2; exit 1; }
cp "$BUILD/cookie-m00.manifest.json" "$out/"
( cd "$BUILD" && shasum -a 256 cookie-m00.img kernel-m00.elf boot.elf ) > "$out/sha256.txt"
shasum -a 256 "$ROOT/kernel/m00/initramfs/m06.cpio" "$BUILD"/userland/*.apk | sed "s#$ROOT/##" > "$out/userland.sha256"
"$ROOT/scripts/env-record.sh" "$out/env.txt" >/dev/null
tier_note "$out/env.txt"
E2="${E2FSPROGS:-/opt/homebrew/opt/e2fsprogs/sbin}"
export NETFWD=",guestfwd=tcp:10.0.2.100:7-cmd:cat,guestfwd=tcp:10.0.2.100:13-cmd:echo cookie-peer-banner"
nscen=$(ls "$ROOT"/tests/m06/[0-9][0-9]-*.sh | wc -l | tr -d ' ')

pass=0; fail=0; skip=0
summary="$out/summary.txt"; : > "$summary"
record() { echo "$1" | tee -a "$summary"; }

check_boot() { # name log -> "" or why
  local log=$1 rc why=""
  rc=$(cat "${log%.log}.rc" 2>/dev/null)
  [ "$rc" = 0 ] || { echo "qemu exit status $rc (124 = timeout)"; return; }
  local ok; ok=$(tr -d '\r' < "$log" | grep -c '^== STATUS .* status=0$')
  [ "$ok" = "$nscen" ] || { echo "$ok/$nscen scenarios with status 0"; return; }
  tr -d '\r' < "$log" | grep -qE '^T .* FAIL|DONE fails=[1-9]|== DISK (MOUNT|UMOUNT) FAILED' && { echo "a test line failed"; return; }
  grep -qF "init-poweroff          PASS" "$log" || { echo "no clean poweroff"; return; }
  grep -qF "COOKIE-M00 RESULT: PASS" "$log" || echo "kernel result not PASS"
}

# sequence NAME [env...]: three boots on one fresh disk, fsck after each.
sequence() {
  local name=$1; shift
  local img="$out/$name.img" why="" b rc
  "$ROOT/scripts/mkdisk.sh" "$img"
  for b in 1 2 3; do
    env TIMEOUT="${TIMEOUT:-600}" DISK="$img" NET=1 "$@" LOG="$out/$name-b$b.log" "$ROOT/scripts/run.sh" m06 ${BOOTARGS:-} >/dev/null 2>&1 && rc=0 || rc=$? # (set -e: a timeout is a result)
    echo $rc > "$out/$name-b$b.rc"
    why=$(check_boot "$out/$name-b$b.log")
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

# Packet loss (Cookie only: the reference kernel has no drop hook).
lossy() {
  local loss="$out/loss.img" rc
  "$ROOT/scripts/mkdisk.sh" "$loss"
  DISK="$loss" NET=1 SMP=2 TIMEOUT=600 LOG="$out/loss.log" "$ROOT/scripts/run.sh" m06 net.drop=7 >/dev/null 2>&1 && rc=0 || rc=$?; echo $rc > "$out/loss.rc"
  rm -f "$loss"
}

# Linux 6.12 reference: three boots on its own fresh image.
reference() {
local ref="$out/linux.img" okref=1 b l
"$ROOT/scripts/mkdisk.sh" "$ref"
for b in 1 2 3; do
  if l=$(DISK="$ref" NET=1 "$ROOT/scripts/linux-ref.sh" m06 2>>"$out/linux-ref.err"); then
    cp "$l" "$out/linux-6.12-b$b.log"
    LC_ALL=C "$E2/e2fsck" -fn "$ref" > "$out/linux-b$b.fsck" 2>&1 || okref=0
  else okref=0; fi
done
rm -f "$ref"
echo $okref > "$out/linux.ok"
}

aside reference; aside lossy
names=()
for cpus in $CPU_PROFILES; do
  for i in $(seq 1 "$runs"); do spawn sequence "m06-smp$cpus-$i" SMP=$cpus; names+=( "m06-smp$cpus-$i" ); done
done
settle
for n in "${names[@]}"; do result "$n" "$n (3 boots, e2fsck clean after each)"; done

together

why=$(check_boot "$out/loss.log")
if [ -z "$why" ] && grep -qE 'COOKIE-M06 net .*retransmits=[1-9]' "$out/loss.log"; then
  pass=$((pass+1)); record "PASS tcp-loss-net.drop=7 ($(grep -oE 'retransmits=[0-9]+ .*dropped=[0-9]+' "$out/loss.log"))"
else fail=$((fail+1)); record "FAIL tcp-loss-net.drop=7: ${why:-no retransmissions}"; fi

if [ "$SERIAL" = 1 ]; then
  sequence tcg-single-smp4 ACCEL=tcg,thread=single SMP=4 TIMEOUT=3300
  result tcg-single-smp4 "tcg-single-smp4 (3 boots)"
fi

diffsrc="m06-smp2-1"; [ -f "$out/$diffsrc-b1.log" ] || diffsrc=$(basename "$(ls "$out"/m06-smp*-1-b1.log | head -1)" -b1.log)
d=0; lines=0; okref=$(cat "$out/linux.ok" 2>/dev/null || echo 0)
for b in 1 2 3; do
  if python3 -I "$ROOT/scripts/diff-linux.py" "$out/$diffsrc-b$b.log" "$out/linux-6.12-b$b.log" > "$out/diff-linux-b$b.txt"; then :; else d=$((d+1)); fi
  lines=$((lines + $(tail -1 "$out/diff-linux-b$b.txt" | grep -oE 'compared_lines=[0-9]+' | cut -d= -f2)))
done
if [ $okref = 1 ] && [ $d = 0 ]; then pass=$((pass+1)); record "PASS linux-differential (3 boots, $lines lines, 0 differences; Linux e2fsck clean)"
else fail=$((fail+1)); record "FAIL linux-differential: $d boots differ, reference ok=$okref"; fi

if hvf_available; then
  sequence hvf-smp2 RNG=1 ACCEL=hvf CPU=host SMP=2
  r=$(cat "$out/hvf-smp2.result"); [ "$r" = ok ] && record "PASS hvf-secondary-smp2 (separate profile)" || record "FAIL hvf-secondary-smp2 (separate profile): $r"
else
  skip=$((skip+1)); record "SKIP hvf-secondary (Hypervisor.framework unavailable)"
fi

settle
record "TOTAL pass=$pass fail=$fail skip=$skip logs=$out"
[ $fail = 0 ]
