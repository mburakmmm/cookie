#!/bin/sh
# The first program of scripts/m14sound.py's machine.
export PATH=/sbin:/bin:/usr/sbin:/usr/bin HOME=/root
mount -t proc proc /proc; mount -t sysfs sys /sys; mount -t devtmpfs dev /dev 2>/dev/null
for m in /mods/*.ko; do [ -f "$m" ] && insmod "$m"; done
sleep 1
if grep -q capture /proc/cmdline; then
echo "=== record"; arecord -q -D plughw:0 -f cd -d 1 /tmp/r.wav; echo "exit $?"; wc -c < /tmp/r.wav
/t/abi capture
else
echo "=== cards"; cat /proc/asound/cards; ls -l /dev/snd
echo "=== aplay -l"; aplay -l; arecord -l
echo "=== amixer"; amixer -c0 contents
echo "=== play"; amixer -q -c0 sset Master 100% unmute
aplay -q -D plughw:0 /t/a.wav; echo "exit $?"
echo "=== resampled"; aplay -q -D plughw:0 /t/c.wav; echo "exit $?"
if [ ! -d /mods ]; then
  echo "=== two at once"; aplay -q -D plughw:0 /t/a.wav & sleep 0.5; aplay -q -D plughw:0 /t/b.wav; echo "exit $?"; wait
  echo "=== default"; sleep 0.5; aplay -q /t/b.wav; echo "exit $?"
fi
echo "=== mmap"; aplay -q -M -D hw:0 /t/a.wav; echo "exit $?"
echo "=== abi"; /t/abi
fi
echo "=== end"
poweroff -f
