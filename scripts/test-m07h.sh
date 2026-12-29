#!/usr/bin/env bash
# M07H trial (ROADMAP M07H): the M07H disk (tests/m07h: minirootfs + the
# wider locked package set) booted twice on Cookie and on Linux 6.12, one
# kernel at a time (PAR=2: side by side; the wall times then say less):
#   boot 1: the test runner installs the packages and configures Alpine's
#           own services (tests/m07h/disk/cookie/tests/10-install.sh);
#   boot 2: Alpine's /sbin/init + OpenRC; the local service runs the
#           workloads (tests/m07h/disk/cookie/w) and powers off.
# e2fsck -fn after every boot; boot logs compared with scripts/diff-linux.py;
# the kernel's errno inventory ([abi] lines) collected for triage.
# Raw logs: artifacts/logs/m07h-<stamp>/. Env: SMP (default 2), TIMEOUT.
. "$(dirname "$0")/common.sh"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"
out="$LOGS/m07h-$stamp"; mkdir -p "$out"
trap swept EXIT
E2="${E2FSPROGS:-/opt/homebrew/opt/e2fsprogs/sbin}"
[ -f "$BUILD/m07h/owners.debugfs" ] || { echo "no M07H root; run scripts/build.sh" >&2; exit 1; }
"$ROOT/scripts/env-record.sh" "$out/env.txt" >/dev/null
cp "$(lock m07h)" "$out/"
summary="$out/summary.txt"; : > "$summary"
record() { echo "$1" | tee -a "$summary"; }
kernel() {
  local k=$1 img b t0 l fs st all
  img="$out/$k.img"; ROOTSET=m07h SIZE=1G FSTYPE=ext4 "$ROOT/scripts/mkalpinedisk.sh" "$img" >/dev/null
  for b in 1 2; do
    t0=$SECONDS
    if [ $k = linux ]; then
      l=$(DISK="$img" NET=1 "$ROOT/scripts/linux-ref.sh" m07 2>>"$out/linux-ref.err") && cp "$l" "$out/$k-b$b.log"
    else
      TIMEOUT="${TIMEOUT:-1800}" DISK="$img" NET=1 RNG=1 SMP="${SMP:-2}" LOG="$out/$k-b$b.log" "$ROOT/scripts/run.sh" m07 >/dev/null 2>&1 || true
    fi
    echo "$k-b$b wall=$((SECONDS - t0))s" >> "$out/wall.txt"
    LC_ALL=C "$E2/e2fsck" -fn "$img" > "$out/$k-b$b.fsck" 2>&1 && fs=clean || fs=ERRORS
    st=$(tr -d '\r' < "$out/$k-b$b.log" 2>/dev/null | grep -c '^== STATUS .* status=0$')
    all=$(tr -d '\r' < "$out/$k-b$b.log" 2>/dev/null | grep -c '^== STATUS ')
    record "$k boot $b: $st/$all scenarios status=0, e2fsck $fs, wall $((SECONDS - t0))s"
  done
  [ "${KEEP_IMG:-0}" = 1 ] || rm -f "$img"  # KEEP_IMG=1: keep the disk for debugfs
}
if [ "${PAR:-1}" -gt 1 ]; then kernel cookie & kernel linux & wait; else kernel cookie; kernel linux; fi
for b in 1 2; do
  python3 -I "$ROOT/scripts/diff-linux.py" "$out/cookie-b$b.log" "$out/linux-b$b.log" > "$out/diff-b$b.txt" && r=same || r=DIFFERENT
  record "linux differential boot $b: $r ($(tail -1 "$out/diff-b$b.txt"))"
done
cat "$out/cookie-b1.log" "$out/cookie-b2.log" 2>/dev/null | tr -d '\r' | grep -E '^\[abi\]|unsupported syscall' | sort | uniq > "$out/abi.txt"
record "errno inventory: $(wc -l < "$out/abi.txt" | tr -d ' ') entries (abi.txt)"
echo "logs: $out"
