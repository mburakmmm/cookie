#!/usr/bin/env bash
# M14 gate: what a real PC needs and the QEMU machine of the other suites
# does not show.
#   - the kernel's console on the UEFI framebuffer, on a machine without a
#     serial port: read back character by character (scripts/screen.py)
#   - the same framebuffer as /dev/dri/card0: tests/m10/abi against Linux
#     6.12 with virtio-gpu, line by line and pixel by pixel; what differs by
#     name is in scripts/m10abi.py (SCREEN). Linux's own driver for such a
#     screen, simpledrm, is not in the reference kernel: not compared
#   - a kernel that ends while a picture is shown brings its text back
#   - full tier: the desktop of Cookie OS on it
#   - PCI bridges: a disk and a network card behind them (root port, PCI
#     bridge in a PCI bridge), started from by UEFI, on both architectures;
#     x86-64: more functions than a small table holds, and QEMU's edu devices
#     at five places, with MSI and DMA of their own (kernel/m00/m14.go)
#   - USB: scripts/m14usb.py (against Linux), m14usbroot.py; /sys and uevents: m14dev.py
#   - the PC's own disks (NVMe, SATA): scripts/m14disks.py, against Linux, with
#     a bad sector, disks that stop answering, and read-only as by default
#   - network cards (e1000e, igb, a USB adapter): scripts/m14net.py, against
#     Linux; cables and cards that come and go
#   - the power button, power-off and reset: scripts/m14power.py
#   - battery, charger, lid: scripts/m14battery.py; the light of the screen:
#     scripts/m14backlight.py; sleep: scripts/m14sleep.py; a Bluetooth controller
#     and an input device that programs play: scripts/m14bluetooth.py
#   - full tier: installation from a USB stick on NVMe and SATA disks, network,
#     kernel update and rollback, power button (cookie-os tests/kernel/pc.sh)
#   - the PC's own keyboard (PS/2) against Linux: scripts/m14kbd.py
#   - sound (HD Audio) with Alpine's ALSA tools, on both architectures:
#     scripts/m14sound.py; what a program meets as on Linux (tests/m14/sound)
# The screen is x86-64 only: arm64 machines have a serial port and virtio-gpu.
# Raw logs and pictures: artifacts/logs/m14-<stamp>/.
. "$(dirname "$0")/common.sh"
. "$ROOT/scripts/gatelib.sh"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"; out="$LOGS/m14-$stamp"; mkdir -p "$out"
summary="$out/summary.txt"; : > "$summary"; pass=0 fail=0 skip=0
record() { echo "$1" | tee -a "$summary"; }
cp "$BUILD/cookie-m00.manifest.json" "$out/"
"$ROOT/scripts/env-record.sh" "$out/env.txt" >/dev/null; tier_note "$out/env.txt"
fw="$(edk2_code)"
export QEMU ACCEL="${ACCEL:-$QEMU_ACCEL}" CPU="${CPU:-$QEMU_CPU}"

other() { local n=$1 rc=0; shift; "$@" > "$out/$n.txt" 2>&1 || rc=$?; echo $rc > "$out/$n.rc"; }
bridges() { # N: boot from the disk behind the bridges, N vCPUs
  local t n=bridges-$1; t=$(mktemp -d /tmp/ckb.XXXXXX); mkdir -p "$t/r"/{sbin,dev,proc,sys}
  probe "$t/r/sbin/init" tests/m14/bridges && "${E2FSPROGS:-/opt/homebrew/opt/e2fsprogs/sbin}/mke2fs" -q -F -t ext4 -d "$t/r" "$t/disk.img" 64M &&
    other $n env SMP=$1 EFI=1 LOG="$out/$n.log" QEMU_ARGS="-device virtio-rng-pci -drive file=$t/disk.img,if=none,format=raw,id=d0
      -device pcie-root-port,id=rp1,chassis=1,addr=0x8 -netdev user,id=n0,net=10.0.2.0/24,restrict=on,guestfwd=tcp:10.0.2.100:80-cmd:cat
      -device virtio-net-pci,netdev=n0,bus=rp1,mac=52:54:00:12:34:56 -device pcie-root-port,id=rp3,chassis=5,addr=0x9 -device pcie-pci-bridge,id=pb,bus=rp3
      -device pci-bridge,id=pb2,bus=pb,chassis_nr=9,addr=3 -device virtio-blk-pci,bus=pb2,addr=6,drive=d0" \
      "$ROOT/scripts/run.sh" boot root=/dev/vda rootfstype=ext4 rw
  cat "$out/$n.log" >> "$out/$n.txt"; rm -rf "${t:?}"
}
edu() { # N vCPUs
  local d=dma_mask=0xffffffffffffffff f s many=""
  for f in 1 2 3 4 5 6 7 0; do for s in 10 11 12 13; do
    many="$many -device pcie-root-port,id=m$s$f,chassis=$s$f,addr=0x$s.$f"; [ $f = 0 ] && many="$many,multifunction=on"
  done; done
  other edu-$1 env SMP=$1 LOG="$out/edu-$1.log" QEMU_ARGS="-device edu,$d -device pcie-root-port,id=rp1,chassis=1 -device edu,bus=rp1,$d
    -device pcie-root-port,id=rp2,chassis=2 -device x3130-upstream,id=up,bus=rp2 -device xio3130-downstream,id=dn1,bus=up,chassis=3
    -device xio3130-downstream,id=dn2,bus=up,chassis=4 -device edu,bus=dn1,$d -device edu,bus=dn2,$d
    -device pcie-root-port,id=rp3,chassis=5 -device pcie-pci-bridge,id=pb,bus=rp3 -device pci-bridge,id=pb2,bus=pb,chassis_nr=9,addr=3 -device edu,bus=pb2,addr=5,$d $many" \
    "$ROOT/scripts/run.sh" m14
  cat "$out/edu-$1.log" >> "$out/edu-$1.txt"
}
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
for c in $CPU_PROFILES; do spawn bridges $c; done
check_bridges() {
  local c
  for c in $CPU_PROFILES; do
    expect bridges-$c "disk and network behind PCI bridges, $c vCPUs" "BRIDGES eth0 ../../devices/pci0000:00/0000:00:08.0/0000:01:00.0/virtio1/net/eth0 <nil>" \
      "BRIDGES address 52:54:00:12:34:56" "BRIDGES subsystem ../../../../../../../class/net <nil> <nil>" "BRIDGES device <nil>" "BRIDGES disk <nil> true <nil>" "BRIDGES network 6 <nil>"
  done
}
sound() { for c in $CPU_PROFILES; do EDK2_CODE="$fw" SMP=$c TIMEOUT=300 spawn other sound-$c python3 "$ROOT/scripts/m14sound.py" "$out/sound-$c" cookie; done; }
check_sound() { for c in $CPU_PROFILES; do expect sound-$c "sound: Alpine's ALSA tools, two programs at once, recording, /dev/snd as on Linux 6.12, $c vCPUs" "cookie: 121 results, heard [((440,), "; done; }
total() { echo "TOTAL pass=$pass fail=$fail skip=$skip logs=$out" | tee -a "$summary"; [ "$fail" = 0 ]; }
if [ $ARCH != amd64 ]; then
  settle; sound; settle; check_bridges; check_sound; skip=1; record "SKIP the screen, MSI: x86-64 only"; total; exit
fi
for c in $CPU_PROFILES; do spawn edu $c; done
for c in $CPU_PROFILES; do SMP=$c spawn screen "smoke-$c" VGA smoke; done
SMP=2 spawn screen fhd $fhd smoke
SMP=2 UNTIL="can be switched off" spawn screen panic VGA panic
SMP=2 spawn screen reset VGA panic panic=-1
picture() {
  local t; t=$(mktemp -d /tmp/ckp.XXXXXX); mkdir -p "$t/r"/{sbin,dev,proc}
  probe "$t/r/sbin/init" tests/m14/picture && "${E2FSPROGS:-/opt/homebrew/opt/e2fsprogs/sbin}/mke2fs" -q -F -t ext4 -d "$t/r" "$t/disk.img" 32M &&
    SMP=2 DISK="$t/disk.img" PICTURE=3366cc UNTIL="can be switched off" screen picture VGA boot root=/dev/vda rootfstype=ext4 rw
  rm -rf "${t:?}"
}
spawn picture
abi=0; desktop=0
if [ -f "$BUILD/linux-ref-full/k.deb" ]; then
  abi=1; export EDK2_CODE="$fw"; SMP=2 spawn other abi python3 "$ROOT/scripts/m10abi.py" "$out/abi" linux screen
  for c in $CPU_PROFILES; do SMP=$c spawn other keyboard-$c python3 "$ROOT/scripts/m14kbd.py" "$out/keyboard-$c"; SMP=$c spawn other usb-$c python3 "$ROOT/scripts/m14usb.py" "$out/usb-$c"
    SMP=$c spawn other devices-$c python3 "$ROOT/scripts/m14dev.py" "$out/devices-$c"
    SMP=$c spawn other disks-$c python3 "$ROOT/scripts/m14disks.py" "$out/disks-$c"
    SMP=$c spawn other net-$c python3 "$ROOT/scripts/m14net.py" "$out/net-$c"; SMP=$c spawn other power-$c python3 "$ROOT/scripts/m14power.py" "$out/power-$c"; SMP=$c spawn other battery-$c python3 "$ROOT/scripts/m14battery.py" "$out/battery-$c"
    for n in backlight bluetooth sleep; do SMP=$c spawn other $n-$c python3 "$ROOT/scripts/m14$n.py" "$out/$n-$c"; done; done
fi
OS=${COOKIE_OS:-$ROOT/../cookie-os}
if [ "${STRESS_SECS:-600}" = 600 ] && [ -x "$OS/tests/kernel/desktop.sh" ] && [ -d "$OS/build/amd64/packages" ]; then
  desktop=1; SMP=2 SCREEN=VGA KERNEL="$BUILD/cookie-m00.img" COOKIE="$ROOT" spawn other desktop "$OS/tests/kernel/desktop.sh" "$out/desktop"
  for c in "nvme e1000e" "sata usb-net" "nvme igb"; do KERNEL="$BUILD/cookie-m00.img" COOKIE="$ROOT" spawn other "pc-${c/ /-}" "$OS/tests/kernel/pc.sh" "$out/pc-${c/ /-}" ${c% *} ${c#* }; done
fi
for c in $CPU_PROFILES; do EDK2_CODE="$fw" SMP=$c spawn other usbroot-$c python3 "$ROOT/scripts/m14usbroot.py" "$out/usbroot-$c"; done
settle; sound; settle # (the sound alone)
check_bridges; check_sound
for c in $CPU_PROFILES; do
  expect usbroot-$c "root on a memory stick; another one pulled out while written to and put back, $c vCPUs" "USBROOT write <nil> read the device <nil>" "USBROOT pulled true" "USBROOT node gone true" \
    "USBROOT mount again <nil>" "USBROOT still there <nil> true write <nil> umount <nil>" "USBROOT END" "FSCK fs clean" "FSCK second clean"
done
for c in $CPU_PROFILES; do expect edu-$c "MSI and DMA of 5 devices behind bridges, 50 functions, $c vCPUs" "PCI functions: 50" "pci-edu-devices        PASS n=5" "COOKIE-M00 RESULT: PASS"; done
for c in $CPU_PROFILES; do
  expect "smoke-$c" "console on the screen, no serial port, $c vCPUs" "COOKIE-M00 RESULT: PASS" "[shim] EXIT code=0" "[shim] POWEROFF" "SCREEN 1280x800, power shutdown" "!$bad"
done
expect fhd "the same at 1920x1080" "COOKIE-M00 RESULT: PASS" "SCREEN 1920x1080, power shutdown" "!$bad"
expect panic "a kernel panic stays on the screen, with everything since the start" "[shim] screen: console on the firmware's framebuffer" "panic: cookie m00 deliberate panic" "main.main()" "[shim] EXIT code=2 reason=exit_group" "power running" "![shim] POWEROFF" "!STATS" "!$bad"
expect reset "a kernel panic with panic= resets the machine" "panic: cookie m00 deliberate panic" "[shim] RESET" "!can be switched off"
expect picture "a kernel that ends under a picture brings its text back" "Kernel panic - not syncing" "[shim] EXIT code=1" "power running" "!$bad"
if [ $abi = 1 ]; then expect abi "card0 on the firmware's screen against Linux 6.12" "screens=3 differences=0"
  for c in $CPU_PROFILES; do expect keyboard-$c "the PC's own keyboard (PS/2) against Linux 6.12: keys, lights, rate, $c vCPUs" "KEYBOARD events=470" " differences=0"; done
  for c in $CPU_PROFILES; do expect usb-$c "USB against Linux 6.12: keyboard, mouse, tablet, memory stick behind hubs, unplugged and back, $c vCPUs" "USB events=" " differences=0"; done
  for c in $CPU_PROFILES; do expect devices-$c "/sys/devices and uevents of USB devices and disks against Linux 6.12, $c vCPUs" "uevents=" " differences=0"; done
  for c in $CPU_PROFILES; do
    expect disks-$c "NVMe and SATA disks against Linux 6.12: names, partitions, contents, writes, a bad sector, $c vCPUs" "DISKS lines=" " differences=0"
    expect disks-$c "NVMe and SATA disks that stop answering are reset and lose nothing, $c vCPUs" "stalled /dev/nvme0n1p1 65536 <nil> <nil> 65536 <nil> true waited true" "stalled /dev/sda1 65536 <nil> <nil> 65536 <nil> true waited true"
    expect disks-$c "the PC's own disks are read-only without cookie.disks=rw, $c vCPUs" "read-only /dev/nvme0n1 <nil> <nil> operation not permitted" "read-only /dev/sda <nil> <nil> operation not permitted" "READONLY unchanged True" "allowed /dev/sda <nil> operation not permitted <nil> 512 <nil> <nil>" "allowed /dev/nvme0n1 <nil> operation not permitted <nil> 512 <nil> <nil>"
    for n in e1000e igb usb; do expect net-$c "network card $n against Linux 6.12: state, TCP, cable or adapter out and in, $c vCPUs" "NET $n lines=" "NET $n lines=2" "!NET $n: "; done
    expect battery-$c "battery, charger and lid from ACPI bytecode against Linux 6.12, $c vCPUs" "BATTERY lines=192 differences=0" "OWN BAT1 is away: true"
    expect backlight-$c "the light of the screen and its keys against Linux 6.12, $c vCPUs" "BACKLIGHT lines=151 differences=0"
    expect bluetooth-$c "/dev/vhci, the HCI user channel and /dev/uhid against Linux 6.12, $c vCPUs" "BLUETOOTH lines=42 differences=0"
    expect sleep-$c "sleep; awake by the alarm, a key and the power button, $c vCPUs" "== END PASS"
    expect power-$c "the power button, power-off and reset against Linux 6.12, $c vCPUs" "POWER poweroff lines=21 differences=0" "POWER reboot lines=21 differences=0" "{'guest': True, 'reason': 'guest-shutdown'}" "{'guest': True, 'reason': 'guest-reset'}"
  done
else skip=$((skip+1)); record "SKIP ABI, keyboard, USB, disks, network cards, power button, battery: no reference kernel; scripts/m10abi.py fetches it"; fi
if [ $desktop = 1 ]; then expect desktop "the desktop on the firmware's screen, with the PC's own keyboard and a USB pointer" " failed=0 "
  for c in nvme-e1000e sata-usb-net nvme-igb; do expect pc-$c "from a USB stick to a disk of the PC, network, kernel update and rollback, power button: $c" " failed=0 " "PASS the new file system is clean" "PASS the EFI system partition is clean"; done
else skip=$((skip+1)); record "SKIP desktop on the firmware's screen: full tier, with cookie-os beside this repository"; fi
total
