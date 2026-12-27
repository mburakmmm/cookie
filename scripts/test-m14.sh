#!/usr/bin/env bash
# M14 gate: what a real PC needs and the QEMU machine of the other suites
# does not show.
#   - the kernel's console on the UEFI framebuffer, on a machine without a
#     serial port: read back character by character (scripts/screen.py)
# x86-64 only: arm64 machines have a serial port and virtio-gpu.
# Raw logs and pictures: artifacts/logs/m14-<stamp>/.
. "$(dirname "$0")/common.sh"
. "$ROOT/scripts/gatelib.sh"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"; out="$LOGS/m14-$stamp"; mkdir -p "$out"
summary="$out/summary.txt"; : > "$summary"; pass=0 fail=0 skip=0
record() { echo "$1" | tee -a "$summary"; }
if [ $ARCH != amd64 ]; then
  record "SKIP M14: x86-64 only"; echo "TOTAL pass=0 fail=0 skip=1 logs=$out" | tee -a "$summary"; exit 0
fi
cp "$BUILD/cookie-m00.manifest.json" "$out/"
"$ROOT/scripts/env-record.sh" "$out/env.txt" >/dev/null; tier_note "$out/env.txt"
fw="$(edk2_code)"
export QEMU ACCEL="${ACCEL:-$QEMU_ACCEL}" CPU="${CPU:-$QEMU_CPU}"

screen() { # NAME DEVICE ARGUMENT...
  local n=$1 rc=0; shift
  python3 "$ROOT/scripts/screen.py" "$out/$n" "$BUILD/cookie-m00.img" "$fw" "$@" > "$out/$n.txt" 2>&1 || rc=$?
  echo $rc > "$out/$n.rc"
}
expect() { # NAME LABEL TEXT... (!TEXT: must not be there)
  local n=$1 label=$2 t why=""; shift 2
  [ "$(cat "$out/$n.rc")" = 0 ] || why="$(tail -1 "$out/$n.txt")"
  for t; do
    if [ "${t#!}" != "$t" ]; then ! grep -qF -- "${t#!}" "$out/$n.txt" || why="$why; there: ${t#!}"
    else grep -qF -- "$t" "$out/$n.txt" || why="$why; missing: $t"; fi
  done
  if [ -z "$why" ]; then pass=$((pass+1)); record "PASS $label"; else fail=$((fail+1)); record "FAIL $label: $why"; fi
}

bad=$'\xef\xbf\xbd' # a cell that is no character
fhd=bochs-display,edid=on,xres=1920,yres=1080
for c in $CPU_PROFILES; do SMP=$c spawn screen "smoke-$c" VGA smoke; done
SMP=2 spawn screen fhd $fhd smoke
SMP=2 UNTIL="can be switched off" spawn screen panic VGA panic
SMP=2 spawn screen reset VGA panic panic=-1
settle
for c in $CPU_PROFILES; do
  expect "smoke-$c" "console on the screen, no serial port, $c vCPUs" "COOKIE-M00 RESULT: PASS" "[shim] EXIT code=0" "[shim] POWEROFF" "SCREEN 1280x800, power shutdown" "!$bad"
done
expect fhd "the same at 1920x1080" "COOKIE-M00 RESULT: PASS" "SCREEN 1920x1080, power shutdown" "!$bad"
expect panic "a kernel panic stays on the screen, with everything since the start" "[shim] screen: console on the firmware's framebuffer" "panic: cookie m00 deliberate panic" "main.main()" "[shim] EXIT code=2 reason=exit_group" "power running" "![shim] POWEROFF" "!STATS" "!$bad"
expect reset "a kernel panic with panic= resets the machine" "panic: cookie m00 deliberate panic" "[shim] RESET" "!can be switched off"
echo "TOTAL pass=$pass fail=$fail skip=$skip logs=$out" | tee -a "$summary"
[ "$fail" = 0 ]
