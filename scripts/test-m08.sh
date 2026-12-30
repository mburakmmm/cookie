#!/usr/bin/env bash
# M08 release boot: the kernel boots a non-Cookie root file system by
# itself, as Linux does with root=: no initramfs; a GPT disk (cmd/mkgpt)
# whose partition 1 is the Alpine 3.21 ext4 root; boot arguments
#   boot root=PARTUUID=<guid> rootfstype=ext4 rw init=/cookie/stage2
# Three boots of one disk (install, persistence, and the same through UEFI
# firmware: EDK2 starts the image as an EFI application), e2fsck of the
# partition after each; a wrong PARTUUID fails cleanly; the A/B update
# from the previous release (scripts/ab-test.sh); injected disk faults
# (scripts/fault-test.sh); the hardware watchdog
# (scripts/watchdog-test.sh); vfat, efivarfs and /dev/watchdog compared with Linux
# 6.12 (scripts/fsdiff.sh); the release
# tool packs, signs (ephemeral OpenSSH key, deleted after the run) and
# verifies the image. Raw logs: artifacts/logs/m08-<stamp>/.
. "$(dirname "$0")/common.sh"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"
out="$LOGS/m08-$stamp"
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
rootsize=$(($(wc -c < "$out/root.ext4")))
"$BUILD/mkgpt" -out "$out/disk.img" -size $(( rootsize / 1048576 + 4 ))M -disk-guid $disk_guid \
  -part "name=root,type=linux,guid=$root_guid,file=$out/root.ext4" > "$out/mkgpt.txt"
rm -f "$out/root.ext4"
first=$(sed -nE 's/^root +LBA +([0-9]+)-.*/\1/p' "$out/mkgpt.txt")
partfsck() { # boot -> rc
  dd if="$out/disk.img" of="$out/part.img" bs=512 skip="$first" count=$(( rootsize / 512 )) 2>/dev/null
  LC_ALL=C "$E2/e2fsck" -fn "$out/part.img" > "$out/b$1.fsck" 2>&1; local rc=$?
  rm -f "$out/part.img"; return $rc
}
# These run beside the release boots, each with its own disks; on a machine
# with few CPUs (CI) one after the other.
beside() { # name, command... -> $out/name.rc
  local name=$1; shift
  ( rc=0; "$@" > "$out/$name.txt" 2> "$out/$name.err" || rc=$?; echo $rc > "$out/$name.rc" ) &
  [ "$(getconf _NPROCESSORS_ONLN)" -ge 6 ] || wait $!
}
# vfat and efivarfs against Linux 6.12, under the same firmware.
beside fsdiff "$ROOT/scripts/fsdiff.sh" "$out/fsdiff"
# Disk faults through the virtio path (scripts/fault-test.sh).
beside fault "$ROOT/scripts/fault-test.sh" "$out/fault"
# The hardware watchdog and a kernel that hangs (scripts/watchdog-test.sh).
beside watchdog "$ROOT/scripts/watchdog-test.sh" "$out/watchdog"

# A/B update from the previous release to this one (scripts/ab-test.sh).
# Runs beside the release boots (its own disk; results merged at the end).
beside ab-summary "$ROOT/scripts/ab-test.sh" "$out/ab"
# Memory in several pieces, all of it used (scripts/m08ram.py).
EDK2_CODE=$(edk2_code) EDK2_VARS=$(edk2_vars) CACHE="${CACHE:-$BUILD/alpine}" BUILD="$BUILD" ARCH=$ARCH python3 "$ROOT/scripts/m08ram.py" "$out/ram" > "$out/ram.txt" 2>&1 && ok "memory ($(tail -1 "$out/ram.txt"))" || bad "memory: $(tail -1 "$out/ram.txt" | cut -c1-300)"
# The last words of a kernel, kept in UEFI variables (scripts/m08crash.py).
EDK2_CODE=$(edk2_code) EDK2_VARS=$(edk2_vars) CACHE="${CACHE:-$BUILD/alpine}" BUILD="$BUILD" ARCH=$ARCH python3 "$ROOT/scripts/m08crash.py" "$out/crash" > "$out/crash.txt" 2>&1 && ok "crash (the last words of a kernel are there at the next start)" || bad "crash: $(tail -1 "$out/crash.txt" | cut -c1-300)"
if [ $ARCH = amd64 ]; then # firmware that is not as good as EDK2 (scripts/m08efi.py)
  EDK2_CODE=$(edk2_code) EDK2_VARS=$(edk2_vars) CACHE="${CACHE:-$BUILD/alpine}" BUILD="$BUILD" ARCH=$ARCH python3 "$ROOT/scripts/m08efi.py" "$out/efi" > "$out/efi.txt" 2>&1 && ok "efi (without a memory attributes table; a fault in the firmware)" || bad "efi: $(tail -1 "$out/efi.txt" | cut -c1-300)"
fi

args="boot root=PARTUUID=$root_guid rootfstype=ext4 rw init=/cookie/stage2"
for b in 1 2 3; do
  log="$out/cookie-b$b.log"
  efi=0; [ $b = 3 ] && efi=1 # boot 3: through UEFI firmware (EDK2), the image as an EFI application
  env EFI=$efi TIMEOUT="${TIMEOUT:-900}" FEED="$feed" DISK="$out/disk.img" NET=1 RNG=1 SMP="${SMP:-2}" LOG="$log" "$ROOT/scripts/run.sh" $args >/dev/null 2>&1 && rc=0 || rc=$? # (set -e)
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
TIMEOUT=120 DISK="$out/disk.img" LOG="$log" "$ROOT/scripts/run.sh" boot root=PARTUUID=00000000-0000-0000-0000-000000000000 >/dev/null 2>&1 || true
t=$(tr -d '\r' < "$log")
if grep -q 'root-mount .*FAIL' <<<"$t" && grep -q 'no such block device' <<<"$t" && ! grep -q '== BOOT' <<<"$t"; then ok "missing-root (reported, init not started)"
else bad "missing-root"; fi
rm -f "$out/disk.img"

# Release pack + verify: an ephemeral OpenSSH ed25519 key (nightly; the
# testing/stable hardware-key path is covered by TestHardwareSignature and
# needs the owner's FIDO2 key), outside the repository, deleted after.
key=$(mktemp -d "${TMPDIR:-/tmp}/cookie-m08key.XXXXXX")
trap 'swept; rm -rf "${key:?}"' EXIT
( cd "$ROOT" && GOOS= GOARCH= CGO_ENABLED=0 go build -o "$BUILD/cookie-release" ./cmd/cookie-release )
ssh-keygen -q -t ed25519 -N "" -C cookie-m08-test -f "$key/id"
rel="$key/rel"
if "$BUILD/cookie-release" pack -build "$BUILD/release" -root "$ROOT" -version "$(cat "$ROOT/VERSION")" -channel nightly \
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

wait
for x in ab-summary fault watchdog; do [ "$(cat "$out/$x.rc")" = 0 ] || bad "$x: exit status $(cat "$out/$x.rc") ($x.err)"; done
while read -r l; do case $l in PASS\ *) ok "${l#PASS }" ;; FAIL\ *) bad "${l#FAIL }" ;; esac; done < <(cat "$out/ab-summary.txt" "$out/fault.txt" "$out/watchdog.txt")
if [ "$(cat "$out/fsdiff.rc")" = 0 ]; then ok "fsdiff (vfat, efivarfs, /dev/watchdog = Linux 6.12: $(sed -n 's/^fsdiff: //p' "$out/fsdiff.txt"); volumes exchanged, fsck_msdos clean)"
else bad "fsdiff: $(grep '^fsdiff:' "$out/fsdiff.txt" | tr '\n' ' ')"; fi

record "TOTAL pass=$pass fail=$fail logs=$out"
[ $fail = 0 ]
