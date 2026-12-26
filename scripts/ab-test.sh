#!/usr/bin/env bash
# A/B update from the previous release to this build (M08H), through UEFI
# variables and firmware boots (tests/m08/ab): the OLD kernel verifies and
# installs the NEW release package; a NEW kernel that panics falls back to
# the real OLD one, and so does one that hangs with interrupts masked (the
# hardware watchdog, cookie.watchdog=); a good trial of NEW is committed and then updates the
# other slot. Then power cuts in the middle of slot updates: QEMU is killed
# while copying, syncing and renaming; the machine must boot from the other
# slot and find both slots whole. Persistent variables: a pflash copy of
# EDK2's store. Usage: ab-test.sh OUTDIR; prints PASS/FAIL lines.
. "$(dirname "$0")/common.sh"
# AB_SELF=1 (make dev): OLD is this source too, under another version. Real
# releases up to 0.1.4 stop in the first UEFI runtime call on a real CPU (a
# stale table walk, fixed after 0.1.4), so with those it is always emulated.
# There is no release for x86-64 before M12: there OLD is always this source.
[ $ARCH = arm64 ] || AB_SELF=1
[ "${AB_SELF:-0}" = 1 ] || export ACCEL="$QEMU_ACCEL" CPU="$QEMU_CPU"
ab="${1:?usage: ab-test.sh OUTDIR}"; mkdir -p "$ab/vars"
E2="${E2FSPROGS:-/opt/homebrew/opt/e2fsprogs/sbin}"
disk_guid=6b6f6f63-6965-4d30-3800-000000000000
root_guid=6b6f6f63-6965-4d30-3800-000000000003
ok() { echo "PASS $1"; }
bad() { echo "FAIL $1"; }
new_v=$(cat "$ROOT/VERSION"); old_v=$(sed -n "s/^version=\([^ ]*\) .*/\1/p" "$ROOT/scripts/old-release.sh")
if [ "${AB_SELF:-0}" = 1 ]; then
  old_v=0.0.1; mkdir -p "$ab/self"
  CLANG="$CLANG" LLD="$LLD" TAGS=nopayload VERSION=$old_v COMMIT=0000000000000000000000000000000000000000 "$ROOT/scripts/image.sh" "$ab/self" > "$ab/old-release.txt" 2>&1
  mv "$ab/self/cookie-m00.img" "$ab/old.efi"; from="this source as $old_v (not a release)"
else from=$("$ROOT/scripts/old-release.sh" "$ab/old.efi" 2> "$ab/old-release.txt"); fi; echo "$from" >> "$ab/old-release.txt"
cmp -s "$ab/old.efi" "$BUILD/release/cookie-m00.img" && bad "release-ab: the two releases are the same image"
# The NEW package, signed with an ephemeral key outside the repository.
key=$(mktemp -d "${TMPDIR:-/tmp}/cookie-abkey.XXXXXX")
trap 'rm -rf "${key:?}"' EXIT
ssh-keygen -q -t ed25519 -N "" -C cookie-ab-test -f "$key/id"
( cd "$ROOT" && GOOS= GOARCH= CGO_ENABLED=0 go build -o "$key/cookie-release" ./cmd/cookie-release
  GOOS= GOARCH= CGO_ENABLED=0 go build -o "$key/mkgpt" ./cmd/mkgpt
  GOOS=linux GOARCH=$ARCH CGO_ENABLED=0 go build -o "$key/cookie-release.guest" ./cmd/cookie-release )
"$key/cookie-release" pack -build "$BUILD/release" -root "$ROOT" -version "$new_v" -channel nightly \
  -commit "$(git -C "$ROOT" rev-parse HEAD)" -source-date "$(git -C "$ROOT" log -1 --format=%ct)" \
  $( [ -n "$(git -C "$ROOT" status --porcelain --untracked-files=no)" ] && echo -dirty ) -key "$key/id" -out "$key/rel/r" > "$ab/pack.txt" 2>&1
cp "$(edk2_vars)" "$ab/efivars.fd"
base="boot root=PARTUUID=$root_guid rootfstype=ext4 rw"
python3 -I - "$ab/vars" "$base init=/cookie/ab" "$base init=/cookie/missing panic=-1" "$base init=/cookie/ab cookie.watchdog=" <<'PY'
import struct, sys, os
d, good, bad, wd = sys.argv[1:]
u = lambda s: s.encode('utf-16-le')
def opt(desc, path, args):
    fp = u(path + '\0')
    dp = struct.pack('<BBH', 4, 4, 4 + len(fp)) + fp + bytes([0x7f, 0xff, 4, 0])
    return struct.pack('<IH', 1, len(dp)) + u(desc + '\0') + dp + u(args)
def put(name, data):
    open(os.path.join(d, name), 'wb').write(struct.pack('<I', 7) + data)  # NV|BS|RT
put('Boot.A', opt('Cookie A', r'\EFI\cookie\a.efi', good + ' slot=a'))
put('Boot.B', opt('Cookie B', r'\EFI\cookie\b.efi', wd + '120 slot=b'))
put('Boot.C', opt('Cookie C', r'\EFI\cookie\c.efi', bad + ' slot=c'))
put('Boot.D', opt('Cookie D', r'\EFI\cookie\c.efi', wd + '15 slot=d'))
PY
SIZE=384M FSTYPE=ext4 "$ROOT/scripts/mkalpinedisk.sh" "$ab/root.ext4" >/dev/null
{ echo "mkdir /cookie/abvars"
  echo "write $ROOT/tests/m08/ab /cookie/ab"; echo "sif /cookie/ab mode 0100755"
  echo "write $key/cookie-release.guest /cookie/cookie-release"; echo "sif /cookie/cookie-release mode 0100755"
  echo "write $ab/old.efi /cookie/old.efi"; echo "write $key/id.pub /cookie/rel.pub"
  echo "write $(ls "$key"/rel/*.tar) /cookie/new.tar"
  for f in "$ab/vars"/*; do echo "write $f /cookie/abvars/${f##*/}"; done; } > "$ab/debugfs.cmd"
E2FSPROGS_FAKE_TIME=1797000000 "$E2/debugfs" -w -f "$ab/debugfs.cmd" "$ab/root.ext4" > "$ab/debugfs.log" 2>&1
# Room for the four images of an update and for one more: a power cut
# between the rename and the release of the replaced file's clusters loses
# them until fsck (FAT has no journal; the same on Linux).
espmib=140 espsec=$((140 * 2048))
python3 -I -c 'import sys; open(sys.argv[1], "wb").truncate(int(sys.argv[2]) << 20)' "$ab/esp.img" $espmib
"$ROOT/scripts/mkfat.sh" "$ab/esp.img" -F 32 -c 2 -S 512 -h 16 -u 63 -o 0 -s $espsec -v ESP
"$key/mkgpt" -out "$ab/disk.img" -size 530M -disk-guid $disk_guid \
  -part "name=root,type=linux,guid=$root_guid,file=$ab/root.ext4" \
  -part "name=esp,type=esp,guid=6b6f6f63-6965-4d30-3800-000000000002,file=$ab/esp.img" > "$ab/mkgpt.txt"
rm -f "${ab:?}/root.ext4" "${ab:?}/esp.img"
espfirst=$(sed -nE 's/^esp +LBA +([0-9]+)-.*/\1/p' "$ab/mkgpt.txt")
abrun() { # name, disk, variables, extra env and run.sh arguments... -> $t
  local name=$1 disk=$2 vars=$3; shift 3
  env EFI=1 EFI_VARS="$vars" DISK="$disk" TIMEOUT="${AB_TIMEOUT:-300}" SMP="${SMP:-2}" LOG="$ab/$name.log" QEMU_ARGS="-device i6300esb" "$@" >/dev/null 2>&1 || true
  t=$(tr -d '\r' < "$ab/$name.log")
}
abcheck() { # name, expected lines (fixed strings)
  local name=$1 why=""; shift
  for l in "$@"; do grep -qF -- "$l" <<<"$t" || why="${why:+$why; }missing: $l"; done
  grep -q '^AB FAIL' <<<"$t" && why="${why:+$why; }$(grep '^AB FAIL' <<<"$t" | head -1)"
  grep -q '^== REMOUNT RO FAILED' <<<"$t" && why="${why:+$why; }remount read-only failed"
  if [ -z "$why" ]; then ok "release-ab-$name"; else bad "release-ab-$name: $why"; fi
}
lehex() { printf '%02x%02x' $((0x$1 & 255)) $((0x$1 >> 8)); } # u16 as efivarfs bytes
d="$ab/disk.img" v="$ab/efivars.fd"
abrun install "$d" "$v" IMG="$ab/old.efi" "$ROOT/scripts/run.sh" $base init=/cookie/ab slot=i
read -r A B C D < <(sed -nE 's/^== AB slots A=([0-9A-F]{4}) B=([0-9A-F]{4}) C=([0-9A-F]{4}) D=([0-9A-F]{4}) .*/\1 \2 \3 \4/p' <<<"$t") || true
[ -n "${D:-}" ] || { bad "release-ab-install: no slots chosen"; A=FFFF B=FFFF C=FFFF D=FFFF; }
abcheck "install ($old_v verifies and installs $new_v; a changed package is refused)" "Cookie Kernel $old_v (commit " "== AB stage=1 slot=i kernel=$old_v" "OK cookie-kernel $new_v" \
  "== AB changed package refused" "== AB installed a.efi = old.efi" "== AB installed b.efi = new.efi" "== AB installed c.efi = new.efi" \
  "order=07000000$(lehex $A)" "next=07000000$(lehex $C)" "init-poweroff          PASS"
abrun rollback "$d" "$v" EFI_NOKERNEL=1 REBOOT=1 FREEZE="slot=d|Cookie Kernel" "$ROOT/scripts/run.sh"
cur=06000000 # BS|RT, set by the firmware
abcheck "rollback ($new_v panics, the firmware starts $old_v again)" "[shim] bootargs (EFI): $base init=/cookie/missing panic=-1 slot=c" "Kernel panic - not syncing: No working init found" \
  "== AB stage=2 slot=a kernel=$old_v BootCurrent=$cur$(lehex $A) BootNext=none BootOrder=07000000$(lehex $A)" "== AB rolled back to $old_v, trial D next=07000000$(lehex $D)"
abcheck "hang ($new_v hangs with interrupts masked before init; the watchdog resets, the firmware starts $old_v again)" "[shim] watchdog started, seconds=15" \
  "== AB stage=3 slot=a kernel=$old_v BootCurrent=$cur$(lehex $A) BootNext=none BootOrder=07000000$(lehex $A)" "== AB rolled back to $old_v, trial B next=07000000$(lehex $B)"
[ "$(grep -c '^frozen: ' "$ab/rollback.log.freeze")" = "${SMP:-2}" ] || bad "release-ab-hang: not frozen: $(tail -1 "$ab/rollback.log.freeze")"
abcheck "trial ($new_v from slot B, committed)" "init-reboot            PASS" "i6300esb watchdog; it caused the last reset" "== AB watchdog stopped" "== AB stage=4 slot=b kernel=$new_v BootCurrent=$cur$(lehex $B) BootNext=none BootOrder=07000000$(lehex $A)" \
  "== AB committed $new_v order=07000000$(lehex $B)$(lehex $A)" "init-poweroff          PASS"
[ "$(grep -c '^\[shim\] RESET$' <<<"$t")" = 3 ] || bad "release-ab-resets: $(grep -c '^\[shim\] RESET$' <<<"$t") resets, want 3 (panic, two reboots)"
order=$(grep -aE '^Cookie Kernel ' <<<"$t" | awk '{print $3}' | tr '\n' ' ')
[ "$order" = "$new_v $old_v $new_v $old_v $new_v " ] || bad "release-ab-kernels: $order"

# Power cuts, each on its own copy: "<console text>:<seconds after it>".
cuts=("== CUT 1 copy:0.3" "== CUT 2 copy:1" "== CUT 1 sync:0" "== CUT 2 sync:0.4" "== CUT 1 rename:0" "== CUT 2 umount:0")
one() { # index: cut, then boot by the firmware
  local i=$1 cut=${cuts[$1]}
  abrun "cut$i" "$ab/cut$i.img" "$ab/cut$i.fd" CUT="$cut" "$ROOT/scripts/run.sh" $base init=/cookie/ab slot=x cut=1
  local seen; seen=$(grep -c '^== CUT' <<<"$t" || true)
  grep -q 'init-poweroff\|Kernel panic' <<<"$t" && bad "release-ab-cut$i: the guest ended by itself"
  dd if="$ab/cut$i.img" of="$ab/cut$i.esp" bs=512 skip="$espfirst" count=$espsec 2>/dev/null
  /sbin/fsck_msdos -n "$ab/cut$i.esp" > "$ab/cut$i.fsck" 2>&1 || true # what the cut left behind: evidence only
  rm -f "${ab:?}/cut$i.esp"
  abrun "cut$i-after" "$ab/cut$i.img" "$ab/cut$i.fd" EFI_NOKERNEL=1 "$ROOT/scripts/run.sh"
  abcheck "cut$i (power cut at \"$cut\" s, $seen steps seen; $(grep -o ' A=[a-zA-Z]* B=[a-z]*' <<<"$t" || true))" "== AB after the power cut: slot=b kernel=$new_v" "B=intact" "init-poweroff          PASS"
  rm -f "${ab:?}/cut$i.img" "${ab:?}/cut$i.fd"
}
for i in "${!cuts[@]}"; do cp -c "$d" "$ab/cut$i.img" 2>/dev/null || cp "$d" "$ab/cut$i.img"; cp "$v" "$ab/cut$i.fd"; done
(
abrun update "$d" "$v" EFI_NOKERNEL=1 "$ROOT/scripts/run.sh"
abcheck "update (the running $new_v replaces slot A)" "== AB stage=5 slot=b kernel=$new_v BootCurrent=$cur$(lehex $B) BootNext=none BootOrder=07000000$(lehex $B)$(lehex $A)" \
  "== AB installed a.efi = new.efi" "== AB updated slot A from $new_v in slot b" "init-poweroff          PASS"
dd if="$d" of="$ab/esp.img" bs=512 skip="$espfirst" count=$espsec 2>/dev/null
if /sbin/fsck_msdos -n "$ab/esp.img" > "$ab/esp.fsck" 2>&1; then ok "release-ab-esp (written by Cookie's vfat, booted by EDK2, fsck_msdos clean)"; else bad "release-ab-esp: fsck_msdos"; fi
rm -f "${ab:?}/esp.img"
) &
for b in 0 1; do # three at a time
  for i in 0 1 2; do one $((b * 3 + i)) & pids[$i]=$!; done
  wait "${pids[@]}"
done
wait
rm -f "${ab:?}/disk.img" "${ab:?}/efivars.fd" "${ab:?}/old.efi"
