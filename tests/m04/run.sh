#!/bin/sh
# M04 scenario runner (busybox sh): every /tests/NN-*.sh in order, framed for
# the Linux differential ("== RUN" / "== STATUS").
for t in /tests/[0-9][0-9]-*.sh; do
	echo "== RUN ${t##*/}"
	sh "$t" 2>&1
	echo "== STATUS ${t##*/} status=$?"
done
