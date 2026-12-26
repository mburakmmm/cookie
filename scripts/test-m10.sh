#!/usr/bin/env bash
# M10 gate: the kernel's display and input, and the desktop on them.
#   - tests/m10/abi: DRM/KMS with dumb buffers, evdev, /proc/PID/exe as the
#     desktop uses them, line by line and pixel by pixel against Linux 6.12
#     (scripts/m10abi.py), under TCG for each vCPU profile
#   - the desktop of Cookie OS (its repository beside this one, or COOKIE_OS),
#     started by UEFI from a disk: tests/kernel/desktop.sh there; and Debian's
#     Wayland programs, unmodified, on its compositor. The full tier runs the
#     desktop under TCG too; the others on HVF only, and say so.
#   - App Store (updates, removal, going back) and the live medium with its
#     installation wizard, started as a CD on a machine with virtio-pci
# Raw logs and pictures: artifacts/logs/m10-<stamp>/.
. "$(dirname "$0")/common.sh"
. "$ROOT/scripts/gatelib.sh"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"; out="$LOGS/m10-$stamp"; mkdir -p "$out"
summary="$out/summary.txt"; : > "$summary"; pass=0 fail=0 skip=0
record() { echo "$1" | tee -a "$summary"; }
OS=${COOKIE_OS:-$ROOT/../cookie-os}
cp "$BUILD/cookie-m00.manifest.json" "$out/"
"$ROOT/scripts/env-record.sh" "$out/env.txt" >/dev/null; tier_note "$out/env.txt"
[ $ARCH = arm64 ] || export EDK2_CODE="$(edk2_code)"
hvf=0; [ $ARCH = arm64 ] && [ "$(uname -s)" = Darwin ] && [ "$(sysctl -n kern.hv_support 2>/dev/null)" = 1 ] && hvf=1

one() { # NAME COMMAND...
  local n=$1 t0=$SECONDS; shift
  local rc=0; "$@" > "$out/$n.txt" 2>&1 || rc=$?; echo $rc > "$out/$n.rc"; echo "$n wall $((SECONDS - t0))s" >> "$out/timing.txt"
}
jobs=()
add() { jobs+=("$1|$2|$3"); local n=$1; shift 3; spawn one "$n" "$@"; }

if [ -f "$BUILD/linux-ref-full/k.deb" ]; then
  if [ "${ACCEL:-tcg}" = hvf ]; then
    add abi-hvf '^DIFF-LINUX .* differences=0$' "ABI against Linux, HVF, 2 vCPUs" env SMP=2 python3 "$ROOT/scripts/m10abi.py" "$out/abi-hvf"
  else
    for c in $CPU_PROFILES; do
      add "abi-$c" '^DIFF-LINUX .* differences=0$' "ABI against Linux, TCG, $c vCPUs" env ACCEL="$QEMU_ACCEL" CPU="$QEMU_CPU" SMP="$c" python3 "$ROOT/scripts/m10abi.py" "$out/abi-$c"
    done
  fi
else skip=$((skip+1)); record "SKIP ABI: no reference kernel (93 MB); scripts/m10abi.py fetches it"; fi

if [ -x "$OS/tests/kernel/desktop.sh" ] && [ -d "$OS/build/$([ $ARCH = arm64 ] || echo "$ARCH/")packages" ]; then
  export KERNEL="$BUILD/cookie-m00.img" COOKIE="$ROOT"
  ok='^DESKTOP checks=[0-9]* failed=0 '
  if [ $hvf = 1 ]; then
    add desktop-hvf "$ok" "desktop, HVF only (not TCG)" env SMP=2 ACCEL=hvf CPU=host "$OS/tests/kernel/desktop.sh" "$out/desktop-hvf"
    add store-hvf "$ok" "App Store, HVF only (not TCG)" env SMP=2 ACCEL=hvf CPU=host "$OS/tests/kernel/desktop.sh" "$out/store-hvf" store
    add install-hvf "$ok" "live CD, installation, start from the disk; virtio-pci; HVF only (not TCG)" env SMP=2 ACCEL=hvf CPU=host BUS=pci "$OS/tests/kernel/install.sh" "$out/install-hvf" cd
    if [ -d "$BUILD/debian" ]; then
      add wayland-hvf "$ok" "Debian's Wayland programs, HVF only (not TCG)" env SMP=2 ACCEL=hvf CPU=host "$OS/tests/kernel/desktop.sh" "$out/wayland-hvf" wayland
    else skip=$((skip+1)); record "SKIP Debian's Wayland programs: not fetched"; fi
  fi
  if [ "${STRESS_SECS:-600}" = 600 ] && [ "${ACCEL:-tcg}" != hvf ]; then # the full tier
    tcg=(env SMP=2 ACCEL="$QEMU_ACCEL" CPU="$QEMU_CPU")
    add desktop-tcg "$ok" "desktop, TCG, 2 vCPUs" "${tcg[@]}" "$OS/tests/kernel/desktop.sh" "$out/desktop-tcg"
    if [ $ARCH = amd64 ]; then # what arm64 has on HVF
      add store-tcg "$ok" "App Store, TCG, 2 vCPUs" "${tcg[@]}" "$OS/tests/kernel/desktop.sh" "$out/store-tcg" store
      add install-tcg "$ok" "live CD, installation, start from the disk, TCG, 2 vCPUs" "${tcg[@]}" "$OS/tests/kernel/install.sh" "$out/install-tcg" cd
      if [ -d "$BUILD/debian" ]; then add wayland-tcg "$ok" "Debian's Wayland programs, TCG, 2 vCPUs" "${tcg[@]}" "$OS/tests/kernel/desktop.sh" "$out/wayland-tcg" wayland; fi
    fi
  fi
else skip=$((skip+1)); record "SKIP desktop: no cookie-os beside this repository"; fi
settle
for j in ${jobs[@]+"${jobs[@]}"}; do
  IFS='|' read -r n want label <<<"$j"
  l=$(grep -E "$want" "$out/$n.txt" | tail -1 || true)
  if [ "$(cat "$out/$n.rc" 2>/dev/null)" = 0 ] && [ -n "$l" ]; then pass=$((pass+1)); record "PASS $label: $l"
  else fail=$((fail+1)); record "FAIL $label: $(grep -E '^FAIL|^m10abi:' "$out/$n.txt" | head -3 | tr '\n' ';' || true)$(tail -1 "$out/$n.txt")"; fi
done
echo "TOTAL pass=$pass fail=$fail skip=$skip logs=$out" | tee -a "$summary"
[ "$fail" = 0 ]
