#!/usr/bin/env bash
# M08 release boot: the kernel boots a non-Cookie root file system by
# itself, as Linux does with root=: no initramfs; a GPT disk (cmd/mkgpt)
# whose partition 1 is the Alpine 3.21 ext4 root; boot arguments
#   boot root=PARTUUID=<guid> rootfstype=ext4 rw init=/cookie/stage2
# Three boots of one disk (install, persistence, and the same through UEFI
# firmware: EDK2 starts the image as an EFI application), e2fsck of the
# partition after each; a wrong PARTUUID fails cleanly; the release
# A/B boot entries through efivarfs with a trial, a commit and a rollback
# after a failed trial (UEFI, persistent variables), the slot images
# written to the ESP by Cookie; vfat and efivarfs compared with Linux
# 6.12 (scripts/fsdiff.sh); the release
# tool packs, signs (ephemeral OpenSSH key, deleted after the run) and
# verifies the image. Raw logs: artifacts/logs/m08-<stamp>/.
. "$(dirname "$0")/common.sh"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"
out="$ROOT/artifacts/logs/m08-$stamp"
mkdir -p "$out"
[ -f "$BUILD/cookie-m00.img" ] || { echo "no image; run scripts/build.sh" >&2; exit 1; }
cp "$BUILD/cookie-m00.manifest.json" "$out/"
"$ROOT/scripts/env-record.sh" "$out/env.txt" >/dev/null
E2="${E2FSPROGS:-/opt/homebrew/opt/e2fsprogs/sbin}"
export NETFWD=",guestfwd=tcp:10.0.2.100:80-cmd:$ROOT/tests/m07/host-peer.sh"
feed="$ROOT/tests/m07/feed.txt"
nscen=$(ls "$ROOT"/tests/m07/disk/cookie/tests/[0-9][0-9]-*.sh | wc -l | tr -d ' ')
pass=0; fail=0
summary="$out/summary.txt"; : > "$summary"
record() { echo "$1" | tee -a "$summary"; }
ok() { pass=$((pass+1)); record "PASS $1"; }
bad() { fail=$((fail+1)); record "FAIL $1"; }

( cd "$ROOT" && GOOS= GOARCH= CGO_ENABLED=0 go build -o "$BUILD/mkgpt" ./cmd/mkgpt )
disk_guid=6b6f6f63-6965-4d30-3800-000000000000
root_guid=6b6f6f63-6965-4d30-3800-000000000003
FSTYPE=ext4 "$ROOT/scripts/mkalpinedisk.sh" "$out/root.ext4" >/dev/null
rootsize=$(stat -f %z "$out/root.ext4" 2>/dev/null || stat -c %s "$out/root.ext4")
"$BUILD/mkgpt" -out "$out/disk.img" -size $(( rootsize / 1048576 + 4 ))M -disk-guid $disk_guid \
  -part "name=root,type=linux,guid=$root_guid,file=$out/root.ext4" > "$out/mkgpt.txt"
rm -f "$out/root.ext4"
first=$(sed -nE 's/^root +LBA +([0-9]+)-.*/\1/p' "$out/mkgpt.txt")
partfsck() { # boot -> rc
  dd if="$out/disk.img" of="$out/part.img" bs=512 skip="$first" count=$(( rootsize / 512 )) 2>/dev/null
  LC_ALL=C "$E2/e2fsck" -fn "$out/part.img" > "$out/b$1.fsck" 2>&1; local rc=$?
  rm -f "$out/part.img"; return $rc
}
# vfat and efivarfs against Linux 6.12, under the same firmware.
"$ROOT/scripts/fsdiff.sh" "$out/fsdiff" > "$out/fsdiff.txt" 2>&1 & diffpid=$!

# A/B boot through UEFI variables (tests/m08/ab): an installer boot writes
# three boot entries through efivarfs and a BootNext trial of slot B; the
# firmware boots B once, B commits itself to BootOrder; a trial of the
# broken slot C (missing init, panic=-1) resets and the firmware falls
# back to B. Persistent variables: a pflash copy of EDK2's store. The ESP is
# partition 2, empty: Cookie writes the slot images through its own vfat.
# Runs beside the release boots (its own disk; results merged at the end).
(
trap - EXIT
summary="$out/ab-summary.txt"; : > "$summary"
ab="$out/ab"; mkdir -p "$ab/vars"
vars_tmpl="${EDK2_VARS:-$(dirname "$(command -v "$QEMU")")/../share/qemu/edk2-aarch64-vars.fd}"
cp "$vars_tmpl" "$ab/efivars.fd"
base="boot root=PARTUUID=$root_guid rootfstype=ext4 rw"
python3 -I - "$ab/vars" "$base init=/cookie/ab" "$base init=/cookie/missing panic=-1" <<'PY'
import struct, sys, os
d, good, bad = sys.argv[1], sys.argv[2], sys.argv[3]
u = lambda s: s.encode('utf-16-le')
def opt(desc, path, args):
    fp = u(path + '\0')
    dp = struct.pack('<BBH', 4, 4, 4 + len(fp)) + fp + bytes([0x7f, 0xff, 4, 0])
    return struct.pack('<IH', 1, len(dp)) + u(desc + '\0') + dp + u(args)
def put(name, data):
    open(os.path.join(d, name), 'wb').write(struct.pack('<I', 7) + data)  # NV|BS|RT
put('Boot.A', opt('Cookie A', r'\EFI\cookie\a.efi', good + ' slot=a'))
put('Boot.B', opt('Cookie B', r'\EFI\cookie\b.efi', good + ' slot=b'))
put('Boot.C', opt('Cookie C', r'\EFI\cookie\c.efi', bad + ' slot=c'))
PY
FSTYPE=ext4 "$ROOT/scripts/mkalpinedisk.sh" "$ab/root.ext4" >/dev/null
{ echo "mkdir /cookie/abvars"; echo "write $ROOT/tests/m08/ab /cookie/ab"; echo "sif /cookie/ab mode 0100755"
  echo "write $BUILD/cookie-m00.img /cookie/kernel.efi"
  for f in "$ab/vars"/*; do echo "write $f /cookie/abvars/${f##*/}"; done; } > "$ab/debugfs.cmd"
E2FSPROGS_FAKE_TIME=1797000000 "$E2/debugfs" -w -f "$ab/debugfs.cmd" "$ab/root.ext4" > "$ab/debugfs.log" 2>&1
python3 -I -c 'import sys; open(sys.argv[1], "wb").truncate(100 << 20)' "$ab/esp.img"
/sbin/newfs_msdos -F 32 -c 2 -S 512 -h 16 -u 63 -o 0 -s 204800 -v ESP "$ab/esp.img" > /dev/null 2>&1
"$BUILD/mkgpt" -out "$ab/disk.img" -size $(( rootsize / 1048576 + 108 ))M -disk-guid $disk_guid \
  -part "name=root,type=linux,guid=$root_guid,file=$ab/root.ext4" \
  -part "name=esp,type=esp,guid=6b6f6f63-6965-4d30-3800-000000000002,file=$ab/esp.img" > "$ab/mkgpt.txt"
rm -f "${ab:?}/root.ext4" "${ab:?}/esp.img"
espfirst=$(sed -nE 's/^esp +LBA +([0-9]+)-.*/\1/p' "$ab/mkgpt.txt")
abrun() { # stage-name, extra env... -> $t
  local name=$1; shift
  env EFI=1 EFI_VARS="$ab/efivars.fd" DISK="$ab/disk.img" TIMEOUT="${AB_TIMEOUT:-480}" SMP="${SMP:-2}" \
    LOG="$ab/$name.log" "$@" >/dev/null 2>&1
  t=$(tr -d '\r' < "$ab/$name.log")
}
abcheck() { # name, why-so-far, expected lines (fixed strings)
  local name=$1 why=$2; shift 2
  for l in "$@"; do grep -qF -- "$l" <<<"$t" || why="${why:+$why; }missing: $l"; done
  grep -q '^AB FAIL' <<<"$t" && why="${why:+$why; }$(grep '^AB FAIL' <<<"$t" | head -1)"
  if [ -z "$why" ]; then ok "release-ab-$name"; else bad "release-ab-$name: $why"; fi
}
lehex() { printf '%02x%02x' $((0x$1 & 255)) $((0x$1 >> 8)); } # u16 as efivarfs bytes
abrun install "$ROOT/scripts/run.sh" $base init=/cookie/ab slot=i
read -r A B C < <(sed -nE 's/^== AB slots A=([0-9A-F]{4}) B=([0-9A-F]{4}) C=([0-9A-F]{4}) .*/\1 \2 \3/p' <<<"$t")
if [ -z "$C" ]; then bad "release-ab-install: no slots chosen"; A=FFFF B=FFFF C=FFFF; fi
cur="BootCurrent=06000000$(lehex $B)" # BS|RT, set by the firmware
abcheck install "" "== AB installed a.efi" "== AB installed b.efi" "== AB installed c.efi" "== AB stage=1 slot=i" "order=07000000$(lehex $A)" "next=07000000$(lehex $B)" "init-poweroff          PASS"
abrun trial EFI_NOKERNEL=1 "$ROOT/scripts/run.sh"
abcheck trial "" "== AB installed a.efi" "[shim] bootargs (EFI): $base init=/cookie/ab slot=b" \
  "== AB stage=2 slot=b $cur BootNext=none BootOrder=07000000$(lehex $A)" "== AB committed order=07000000$(lehex $B)$(lehex $A)" "init-poweroff          PASS"
abrun rollback EFI_NOKERNEL=1 REBOOT=1 "$ROOT/scripts/run.sh"
abcheck rollback "" "== AB stage=3 slot=b $cur BootNext=none BootOrder=07000000$(lehex $B)$(lehex $A)" "== AB trial C next=07000000$(lehex $C)" \
  "init-reboot            PASS" "[shim] bootargs (EFI): $base init=/cookie/missing panic=-1 slot=c" \
  "Kernel panic - not syncing: No working init found" \
  "== AB stage=4 slot=b $cur BootNext=none BootOrder=07000000$(lehex $B)$(lehex $A)" "== AB rollback slot=b" "init-poweroff          PASS"
[ "$(grep -c '^\[shim\] RESET$' <<<"$t")" = 2 ] || bad "release-ab-resets: $(grep -c '^\[shim\] RESET$' <<<"$t") resets, want 2 (reboot, panic)"
dd if="$ab/disk.img" of="$ab/esp.img" bs=512 skip="$espfirst" count=204800 2>/dev/null
if /sbin/fsck_msdos -n "$ab/esp.img" > "$ab/esp.fsck" 2>&1; then ok "release-ab-esp (written by Cookie's vfat, booted by EDK2, fsck_msdos clean)"; else bad "release-ab-esp: fsck_msdos"; fi
rm -f "${ab:?}/disk.img" "${ab:?}/efivars.fd" "${ab:?}/esp.img"
) & abpid=$!

args="boot root=PARTUUID=$root_guid rootfstype=ext4 rw init=/cookie/stage2"
for b in 1 2 3; do
  log="$out/cookie-b$b.log"
  efi=0; [ $b = 3 ] && efi=1 # boot 3: through UEFI firmware (EDK2), the image as an EFI application
  env EFI=$efi TIMEOUT="${TIMEOUT:-900}" FEED="$feed" DISK="$out/disk.img" NET=1 RNG=1 SMP="${SMP:-2}" LOG="$log" "$ROOT/scripts/run.sh" $args >/dev/null 2>&1
  rc=$?
  t=$(tr -d '\r' < "$log")
  why=""
  [ $rc = 0 ] || why="qemu exit status $rc"
  [ -z "$why" ] && ! grep -q "^Cookie Kernel $(cat "$ROOT/VERSION") (commit " <<<"$t" && why="no version banner"
  [ -z "$why" ] && ! grep -q '\[linux\] vda: GPT, 1 partitions' <<<"$t" && why="GPT not read"
  [ -z "$why" ] && ! grep -q '\[linux\] VFS: mounted root (ext4 filesystem) read-write on device vda1' <<<"$t" && why="root not mounted"
  [ -z "$why" ] && grep -qF 'initramfs-unpack' <<<"$t" && why="an initramfs was used"
  n=$(grep -c '^== STATUS .* status=0$' <<<"$t" || true)
  [ -z "$why" ] && [ "$n" != "$nscen" ] && why="$n/$nscen scenarios with status 0"
  [ -z "$why" ] && ! grep -q "^== BOOT $b$" <<<"$t" && why="not boot $b of the disk"
  [ -z "$why" ] && grep -qE '== REMOUNT RO FAILED|^MISSING: |Traceback' <<<"$t" && why="a check failed"
  [ -z "$why" ] && ! grep -qF "init-poweroff          PASS" <<<"$t" && why="no clean poweroff"
  if [ $efi = 1 ] && [ -z "$why" ]; then
    grep -q 'Cookie EFI stub' <<<"$t" || why="not started by the firmware as an EFI application"
    grep -qF "[shim] bootargs (EFI): $args" <<<"$t" || why="${why:+$why; }boot arguments not from the UEFI load options"
  fi
  partfsck $b || why="${why:+$why; }e2fsck of vda1 not clean"
  how="root=PARTUUID, no initramfs"; [ $efi = 1 ] && how="UEFI (EDK2) -> EFI stub, $how"
  if [ -z "$why" ]; then ok "release-boot-$b ($how, $n/$nscen scenarios, e2fsck clean)"; else bad "release-boot-$b: $why"; fi
done

# A root that does not exist: a clear failure, no init.
log="$out/cookie-noroot.log"
TIMEOUT=120 DISK="$out/disk.img" LOG="$log" "$ROOT/scripts/run.sh" boot root=PARTUUID=00000000-0000-0000-0000-000000000000 >/dev/null 2>&1
t=$(tr -d '\r' < "$log")
if grep -q 'root-mount .*FAIL' <<<"$t" && grep -q 'no such block device' <<<"$t" && ! grep -q '== BOOT' <<<"$t"; then ok "missing-root (reported, init not started)"
else bad "missing-root"; fi
rm -f "$out/disk.img"

# Release pack + verify: an ephemeral OpenSSH ed25519 key (nightly; the
# testing/stable hardware-key path is covered by TestHardwareSignature and
# needs the owner's FIDO2 key), outside the repository, deleted after.
key=$(mktemp -d "${TMPDIR:-/tmp}/cookie-m08key.XXXXXX")
trap 'rm -rf "$key"' EXIT
( cd "$ROOT" && GOOS= GOARCH= CGO_ENABLED=0 go build -o "$BUILD/cookie-release" ./cmd/cookie-release )
ssh-keygen -q -t ed25519 -N "" -C cookie-m08-test -f "$key/id"
rel="$key/rel"
if "$BUILD/cookie-release" pack -build "$BUILD" -root "$ROOT" -version "$(cat "$ROOT/VERSION")" -channel nightly \
     -commit "$(git -C "$ROOT" rev-parse HEAD)" -source-date "$(git -C "$ROOT" log -1 --format=%ct)" \
     $( [ -n "$(git -C "$ROOT" status --porcelain --untracked-files=no)" ] && echo -dirty ) -key "$key/id" -out "$rel/r" > "$out/pack.txt" 2>&1 &&
   "$BUILD/cookie-release" verify -pub "$key/id.pub" "$rel"/cookie-kernel-*.tar > "$out/verify.txt" 2>&1 &&
   ssh-keygen -Y verify -f <(echo "rel@test $(cat "$key/id.pub")") -I rel@test -n cookie-release \
     -s "$rel/r/manifest.json.sig" < "$rel/r/manifest.json" > "$out/verify-openssh.txt" 2>&1; then
  cp "$rel/r/manifest.json" "$out/release-manifest.json"
  # Tamper: one byte of the image.
  printf 'X' | dd of="$rel/r/Image" bs=1 seek=4096 conv=notrunc 2>/dev/null
  if "$BUILD/cookie-release" verify -pub "$key/id.pub" "$rel/r" > "$out/verify-tampered.txt" 2>&1; then bad "release-verify: a tampered image verified"
  else ok "release-pack-verify (SSH signature; verified by cookie-release and OpenSSH; a one-byte change rejected)"; fi
else bad "release-pack-verify (see pack.txt, verify.txt, verify-openssh.txt)"; fi

wait $abpid || true
while read -r l; do case $l in PASS\ *) ok "${l#PASS }" ;; FAIL\ *) bad "${l#FAIL }" ;; esac; done < "$out/ab-summary.txt"
if wait $diffpid; then ok "fsdiff (vfat, efivarfs = Linux 6.12: $(sed -n 's/^fsdiff: //p' "$out/fsdiff.txt"); volumes exchanged, fsck_msdos clean)"
else bad "fsdiff: $(grep '^fsdiff:' "$out/fsdiff.txt" | tr '\n' ' ')"; fi

record "TOTAL pass=$pass fail=$fail logs=$out"
[ $fail = 0 ]
