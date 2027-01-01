#!/usr/bin/env bash
# The hardware watchdog (M08H): QEMU's i6300esb with and without firmware.
#   user    /dev/watchdog across four boots of one disk (tests/m08/wd):
#           magic close, pings, no ping, a close without 'V', busybox
#           watchdog, a normal reboot; the boot status after each
#   hang    cookie.watchdog=N and a kernel that hangs with interrupts masked
#           while it starts (scripts/freeze.py): the machine is reset
#   control the same hang without the watchdog: the machine stays hung
#   args    no device, or a wrong value: reported, the boot goes on
# Usage: watchdog-test.sh OUTDIR; prints PASS/FAIL lines.
. "$(dirname "$0")/common.sh"
out="${1:?usage: watchdog-test.sh OUTDIR}"; mkdir -p "$out"
E2="${E2FSPROGS:-/opt/homebrew/opt/e2fsprogs/sbin}"
probe "$out/wdprobe" tests/m08/wdprobe
FSTYPE=ext4 "$ROOT/scripts/mkalpinedisk.sh" "$out/root.img" >/dev/null 2>&1
printf 'write %s /cookie/wd\nsif /cookie/wd mode 0100755\nwrite %s /cookie/wdprobe\nsif /cookie/wdprobe mode 0100755\n' \
  "$ROOT/tests/m08/wd" "$out/wdprobe" > "$out/debugfs.cmd"
"$E2/debugfs" -w -f "$out/debugfs.cmd" "$out/root.img" > "$out/debugfs.log" 2>&1
dev="-device i6300esb"
boot() { # name, VAR=value..., "--", boot arguments -> $t
  local name=$1 ev=(); shift
  while [ "$1" != -- ]; do ev+=( "$1" ); shift; done; shift
  cp -c "$out/root.img" "$out/$name.img" 2>/dev/null || cp "$out/root.img" "$out/$name.img"
  run() {
    env LOG="$out/$name.log" DISK="$out/$name.img" SMP=2 TIMEOUT=200 ${ev[@]+"${ev[@]}"} \
      "$ROOT/scripts/run.sh" boot root=vda rootfstype=ext4 rw "$@" >/dev/null 2>&1 || true
  }
  run "$@"
  if grep -qs 'QEMU does not answer' "$out/$name.log.freeze"; then # not the kernel's fault: once more, and said
    echo "NOTE watchdog-$name: QEMU itself hung while the machine was being stopped (host bug); second and last try"
    mv "$out/$name.log" "$out/$name-qemu-hung.log"
    cp -c "$out/root.img" "$out/$name.img" 2>/dev/null || cp "$out/root.img" "$out/$name.img"
    run "$@"
  fi
  t=$(tr -d '\r' < "$out/$name.log"); rm -f "${out:?}/$name.img"
}
check() { # name (text), expected lines (fixed strings)...
  local name=$1 why=""; shift
  for l in "$@"; do grep -qF -- "$l" <<<"$t" || why="${why:+$why; }missing: $l"; done
  grep -q 'WD FAIL' <<<"$t" && why="${why:+$why; }$(grep 'WD FAIL' <<<"$t" | head -1)"
  if [ -z "$why" ]; then echo "PASS watchdog-$name"; else echo "FAIL watchdog-$name: $why"; fi
}
expired="i6300esb watchdog; it caused the last reset"
user() {
  boot user REBOOT=1 QEMU_ARGS="$dev" -- init=/cookie/wd
  local st; st=$(grep -a '^GETBOOTSTATUS' <<<"$t" | sed 's/.*value=//' | tr '\n' ' ')
  [ "$st" = "0x0 0x20 0x20 0x0 " ] || t="$t
WD FAIL boot status per boot: $st"
  [ "$(grep -c "$expired" <<<"$t")" = 2 ] || t="$t
WD FAIL resets by the watchdog: $(grep -c "$expired" <<<"$t"), want 2"
  check "user (/dev/watchdog: magic close, pings, expiry, busybox watchdog; boot status 0, 0x20, 0x20, 0)" 'identity "i6300ESB timer"' \
    "WD alive 4 s after the magic close" "WD alive after 7 s with pings" "WD 2 s without a ping" "watchdog0: watchdog did not stop!" "WD closed without V" \
    "WD alive with busybox watchdog" "WD alive after busybox watchdog ended" "== WD stage=4" "init-poweroff          PASS"
  grep -q 'WD 4 s without a ping' <<<"$t" && echo "FAIL watchdog-user: the timeout of 3 s came late"
}
hang() { # the second boot shows the reset; it is not frozen again. Init lives for
  # 8 s: a busy host may start freeze.py later than a kernel without one ends.
  boot hang REBOOT=1 FREEZE="Cookie Kernel" QEMU_ARGS="$dev" -- init=/bin/sleep cookie.watchdog=6 panic=0 -- 8
  check "hang (interrupts masked on every CPU while it starts: reset after cookie.watchdog=6)" "watchdog started, seconds=6" "$expired"
  [ "$(grep -c '^frozen: ' "$out/hang.log.freeze")" = 2 ] || echo "FAIL watchdog-hang: not frozen: $(tail -1 "$out/hang.log.freeze")"
}
control() {
  boot control TIMEOUT=25 REBOOT=1 FREEZE="Cookie Kernel" QEMU_ARGS="$dev" -- init=/bin/sleep -- 8
  check "control (the same hang without cookie.watchdog=: the machine stays hung)" "Cookie Kernel" "[run.sh] TIMEOUT"
  if [ "$(grep -c '^frozen: ' "$out/control.log.freeze")" != 2 ] || [ "$(grep -c '^Cookie Kernel' <<<"$t")" != 1 ] || grep -q '== WD' <<<"$t"; then echo "FAIL watchdog-control: not hung"; fi
}
args() {
  boot nodev -- init=/bin/true cookie.watchdog=5
  check "nodevice (reported)" "cookie.watchdog=: no watchdog device; NOT started" "Kernel panic - not syncing"
  boot badarg QEMU_ARGS="$dev" -- init=/bin/true cookie.watchdog=2047
  check "badvalue (reported)" "cookie.watchdog=: want 1 to 2046 seconds; NOT started" "Kernel panic - not syncing"
}
user & hang & control & args &
wait
rm -f "${out:?}/root.img" "${out:?}/wdprobe"
