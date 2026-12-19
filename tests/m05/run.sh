#!/bin/sh
for t in /tests/[0-9][0-9]-*.sh; do
	echo "== RUN ${t##*/}"
	sh "$t" 2>&1
	echo "== STATUS ${t##*/} status=$?"
done
