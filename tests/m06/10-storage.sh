#!/bin/sh
# Persistence across reboots: stage 1 writes, stage 2 (next boot) verifies
# and changes, stage 3 verifies the changes. Timestamps, inode numbers and
# free-space figures are not printed (they differ between kernels).
D=/mnt/disk
stage=$(cat $D/.stage 2>/dev/null || echo 0)
echo "stage $stage"
cat $D/docs/readme.txt
readlink $D/link-to-readme; cat $D/link-to-readme
case $stage in
0)
	mkdir -p $D/a/b/c && echo deep > $D/a/b/c/file
	seq 1 20000 > $D/numbers
	ln $D/numbers $D/numbers.hard
	ln -s a/b/c/file $D/sym && ln -s "$(printf '%0100d' 0)" $D/longsym
	for i in $(seq 1 200); do echo "entry $i" > $D/a/f$i; done
	chmod 640 $D/numbers && chown 1000:1000 $D/a/b
	mkfifo $D/fifo
	/tests/bin/diskio write $D
	echo 1 > $D/.stage
	;;
1)
	ls $D | sort | tr '\n' ' '; echo
	cat $D/a/b/c/file; md5sum < $D/numbers; stat -c '%h %a %U' $D/numbers $D/numbers.hard; stat -c '%U %G' $D/a/b
	readlink $D/sym; cat $D/sym; readlink $D/longsym | wc -c
	ls $D/a | wc -l; cat $D/a/f137
	test -p $D/fifo && echo fifo-kept
	/tests/bin/diskio verify $D
	rm $D/numbers.hard $D/a/f1* && mv $D/a/b $D/moved && rmdir $D/moved/c 2>&1 | sed 's/.*:/rmdir:/'
	rm $D/moved/c/file && rmdir $D/moved/c && rm -r $D/a
	echo 2 > $D/.stage
	;;
2)
	ls $D | sort | tr '\n' ' '; echo
	stat -c '%h' $D/numbers; test -e $D/a || echo a-removed; ls -A $D/moved | wc -l
	/tests/bin/diskio again $D
	echo 3 > $D/.stage
	;;
esac
