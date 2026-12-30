#!/usr/bin/env bash
# Disk faults through the real virtio path (M08H): QEMU's blkdebug driver
# fails a flush, or a write, after a number of writes, on an ext4 and a
# vfat volume (tests/m08/fault). The program that called fsync must see
# EIO; after a failed flush the volume must stop, after a failed block the
# repeated fsync must succeed; and after a reboot every file whose fsync
# succeeded must be there. Usage: fault-test.sh OUTDIR; prints PASS/FAIL.
. "$(dirname "$0")/common.sh"
out="${1:?usage: fault-test.sh OUTDIR}"; mkdir -p "$out"
E2="${E2FSPROGS:-/opt/homebrew/opt/e2fsprogs/sbin}"
FSTYPE=ext4 "$ROOT/scripts/mkalpinedisk.sh" "$out/root.img" >/dev/null 2>&1
printf 'write %s /cookie/fault\nsif /cookie/fault mode 0100755\n' "$ROOT/tests/m08/fault" > "$out/debugfs.cmd"
"$E2/debugfs" -w -f "$out/debugfs.cmd" "$out/root.img" > "$out/debugfs.log" 2>&1
boot() { # name, -drive value of vda, arguments...
  local name=$1 drive=$2; shift 2
  cp -c "$out/root.img" "$out/$name.root" 2>/dev/null || cp "$out/root.img" "$out/$name.root"
  LOG="$out/$name.log" DISK="$out/$name.root" SMP=2 TIMEOUT=200 QEMU_ARGS="-drive $drive,if=none,format=raw,id=f0 -device virtio-blk-device,drive=f0" \
    "$ROOT/scripts/run.sh" boot root=vdb rootfstype=ext4 rw init=/cookie/fault "$@" >/dev/null 2>&1 || true
  t=$(tr -d '\r' < "$out/$name.log"); rm -f "${out:?}/$name.root"
}
one() { # fs, kind (flush|write), writes before the fault (for ext4 the next one is of a file)
  local fs=$1 kind=$2 after=$3 n="$1-$2" why="" s img="$out/$1-$2.img"
  python3 -I -c 'import sys; open(sys.argv[1], "wb").truncate(64 << 20)' "$img"
  if [ $fs = ext4 ]; then E2FSPROGS_FAKE_TIME=1797000000 "$E2/mke2fs" -q -t ext4 -b 4096 "$img"
  else "$ROOT/scripts/mkfat.sh" "$img" -F 32 -c 1 -S 512 -h 16 -u 63 -o 0 -s 131072; fi
  { for ((s = 1; s <= after; s++)); do printf '[set-state]\nevent = "write_aio"\nstate = "%d"\nnew_state = "%d"\n' $s $((s + 1)); done
    printf '[inject-error]\nevent = "write_aio"\niotype = "%s"\nstate = "%d"\nerrno = "5"\nonce = "on"\n' $kind $((after + 1)); } > "$out/$n.conf"
  boot "$n" "file.driver=blkdebug,file.config=$out/$n.conf,file.image.driver=file,file.image.filename=$img" fs=$fs kind=$kind phase=fault
  local seen synced; seen=$(sed -n 's/^== FAULT //p' <<<"$t"); synced=$(sed -n 's/^== SYNCED \([0-9]*\)$/\1/p' <<<"$t")
  [ -n "$synced" ] || why="the fault phase did not finish"
  grep -q '^FAULT FAIL' <<<"$t" && why=$(grep '^FAULT FAIL' <<<"$t" | tr '\n' ';')
  grep -q 'init-poweroff          PASS' <<<"$t" || why="$why no clean poweroff"
  if [ -n "$synced" ]; then
    boot "$n-check" "file=$img" fs=$fs phase=check synced=$synced
    grep -q "^== CHECKED $synced files" <<<"$t" || why="$why; check phase"
    grep -q '^FAULT FAIL' <<<"$t" && why="$why; $(grep '^FAULT FAIL' <<<"$t" | head -1)"
    [ $fs = ext4 ] && { "$E2/e2fsck" -fn "$img" > "$out/$n.fsck" 2>&1 || why="$why; e2fsck"; }
  fi
  if [ -z "$why" ]; then echo "PASS fault-$n ($seen)"; else echo "FAIL fault-$n: $why"; fi
  rm -f "${img:?}"
}
one ext4 flush 24 & one ext4 write "${DATA_WRITE:-24}" & one vfat flush 24 & one vfat write 31 &
wait
rm -f "${out:?}/root.img"
