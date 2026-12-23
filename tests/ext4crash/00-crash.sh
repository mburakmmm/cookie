#!/bin/sh
# ext4 crash test (scripts/test-ext4-crash.sh), run by the M07 stage 2.
# First boot: write files, fsync them, then churn the file system (create,
# append, rename, delete, occasional sync) until the host kills the VM.
# Next boot (after the kernel replayed the journal): the synced files must
# be intact, and every file left by the churn must hold only its own bytes
# (data=ordered: no stale or foreign data, whatever size survived).
D=/var/crash
if [ ! -f /cookie/crash-armed ]; then
	rm -rf $D; mkdir -p $D/keep $D/c
	i=1
	while [ $i -le 20 ]; do head -c $((i * 7001)) /dev/urandom > $D/keep/f$i; i=$((i + 1)); done
	(cd $D/keep && sha256sum f* > ../keep.sha)
	sync
	echo armed > /cookie/crash-armed
	sync
	echo "== CRASH-READY"
	n=0
	while :; do
		n=$((n + 1))
		d=$D/c/$((n % 10)); mkdir -p $d
		f=$d/x$n
		yes "$f" | head -c $(((n * 4099) % 300000)) > $f
		[ $((n % 7)) = 0 ] && rm -f $D/c/$(((n + 3) % 10))/x$((n - 20))
		[ $((n % 13)) = 0 ] && mv $f $f.m
		[ $((n % 50)) = 0 ] && sync
		[ $((n % 100)) = 0 ] && echo "churn $n"
	done
fi
echo "== VERIFY"
(cd $D/keep && sha256sum -c ../keep.sha > /dev/null 2>&1) && echo "synced files intact: yes" || echo "synced files intact: NO"
cnt=0; bad=0
for f in $(find $D/c -type f); do
	cnt=$((cnt + 1))
	base=${f%.m}
	sz=$(stat -c %s "$f")
	yes "$base" | head -c "$sz" | cmp -s - "$f" || { bad=$((bad + 1)); echo "BAD $f $sz"; }
done
[ $cnt -gt 0 ] && echo "churn files checked: yes" || echo "churn files checked: NONE"
echo "churn files with foreign or stale bytes: $bad"
rm -f /cookie/crash-armed
