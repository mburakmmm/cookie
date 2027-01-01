#!/usr/bin/env bash
# M11 gate: isolation, and Arch Linux, against Linux 6.12 line by line.
#   - scripts/m11.py: capabilities, namespaces, control groups v2, seccomp,
#     inotify, unix sockets, Landlock, the mount API, POSIX message queues, /dev/net/tun
#   - scripts/m11arch.py: unmodified packages of Arch Linux (x86-64) and Arch
#     Linux ARM on an ext4 disk (scripts/mkarch.sh): base tools, pacman,
#     bubblewrap, crun, git, Python; and with systemd as PID 1. A scenario that
#     fails on both systems is a failure, not an agreement.
#   - scripts/m115ts.py: unmodified Tailscale between two machines, with a
#     Headscale of our own; each pair of Cookie and Linux (scripts/fetch-tailscale.sh)
# On each vCPU count of CPU_PROFILES; the scenarios of Arch on 2 (gate) or all.
# Raw logs: artifacts/logs/m11-<stamp>/.
. "$(dirname "$0")/common.sh"
. "$ROOT/scripts/gatelib.sh"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"; out="$LOGS/m11-$stamp"; mkdir -p "$out"
summary="$out/summary.txt"; : > "$summary"; pass=0 fail=0 skip=0
record() { echo "$1" | tee -a "$summary"; }
cp "$BUILD/cookie-m00.manifest.json" "$out/"
"$ROOT/scripts/env-record.sh" "$out/env.txt" >/dev/null; tier_note "$out/env.txt"
export QEMU ACCEL="${ACCEL:-$QEMU_ACCEL}" CPU="${CPU:-$QEMU_CPU}"
[ $ARCH != amd64 ] || { EDK2_CODE="$(edk2_code)"; export EDK2_CODE; }
unset INIT KARGS KINDS TIMEOUT
parts="caps ns cgroup seccomp notify unix landlock mount mq tun ip6 swap fuse ptrace"
run() { local n=$1 rc=0; shift; "$@" > "$out/$n.txt" 2>&1 || rc=$?; echo $rc > "$out/$n.rc"; }
good() { # NAME WHAT LEAST: at least LEAST lines, the same on both
  local l; l=$(grep -aoE 'lines=[0-9]+ differences=0$' "$out/$1.txt" 2>/dev/null | tail -1 | grep -oE '[0-9]+' | head -1) || true
  if [ "$(cat "$out/$1.rc" 2>/dev/null)" = 0 ] && [ "${l:-0}" -ge "$3" ]; then pass=$((pass+1)); record "PASS $2 ($l lines)"
  else fail=$((fail+1)); record "FAIL $2 (see $1.txt: $(tail -1 "$out/$1.txt" 2>/dev/null | cut -c1-160))"; fi
}
if [ ! -f "$BUILD/linux-ref-full/k.deb" ]; then
  record "SKIP all: no reference kernel; scripts/m10abi.py fetches it"; echo "TOTAL pass=0 fail=0 skip=1" | tee -a "$summary"; exit 0
fi
arch=0; cpus="$CPU_PROFILES"; [ "${STRESS_SECS:-600}" = 600 ] || cpus=2
if [ -f "$BUILD/arch/arch.img" ]; then
  arch=1
  for c in $cpus; do
    SMP=$c TIMEOUT=1800 spawn run "arch-$c" python3 "$ROOT/scripts/m11arch.py" "$out/arch-$c"
    SMP=$c TIMEOUT=600 INIT=systemd spawn run "systemd-$c" python3 "$ROOT/scripts/m11arch.py" "$out/systemd-$c"
  done
fi
ts=0
if [ -f "$BUILD/tailscale/version" ]; then
  ts=1
  for k in "cookie cookie" "linux cookie" "cookie linux"; do
    SMP=2 TIMEOUT=600 spawn run "tailscale-${k/ /-}" python3 "$ROOT/scripts/m115ts.py" "$out/tailscale-${k/ /-}" $k
  done
fi
# (the long ones first)
for c in $CPU_PROFILES; do for p in $parts; do SMP=$c spawn run "$p-$c" python3 "$ROOT/scripts/m11.py" "$out/$p-$c" "$p"; done; done
settle
for c in $CPU_PROFILES; do
  for p in caps:150 ns:495 cgroup:180 seccomp:120 notify:250 unix:325 landlock:460 mount:310 mq:100 tun:465 ip6:115 swap:80 fuse:220 ptrace:170; do good "${p%:*}-$c" "${p%:*} against Linux 6.12, $c vCPUs" "${p#*:}"; done
done
if [ $arch = 1 ]; then
  for c in $cpus; do
    good "arch-$c" "Arch Linux: base, pacman, bubblewrap, crun, git, Python against Linux 6.12, $c vCPUs" 180
    good "systemd-$c" "Arch Linux with systemd as PID 1 against Linux 6.12, $c vCPUs" 70
  done
else skip=$((skip+1)); record "SKIP Arch Linux: no $BUILD/arch/arch.img; scripts/mkarch.sh makes it"; fi
if [ $ts = 1 ]; then
  for k in cookie-cookie linux-cookie cookie-linux; do
    if [ "$(cat "$out/tailscale-$k.rc" 2>/dev/null)" = 0 ]; then pass=$((pass+1)); record "PASS Tailscale, $k: login, ping, a page over IPv4 and IPv6, 20 MB, down and up"
    else fail=$((fail+1)); record "FAIL Tailscale, $k (see tailscale-$k.txt: $(tail -1 "$out/tailscale-$k.txt" 2>/dev/null | cut -c1-160))"; fi
  done
else skip=$((skip+1)); record "SKIP Tailscale: no $BUILD/tailscale; scripts/fetch-tailscale.sh fetches it"; fi
echo "TOTAL pass=$pass fail=$fail skip=$skip" | tee -a "$summary"
[ $fail = 0 ]
