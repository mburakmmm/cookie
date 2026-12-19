#!/bin/sh
# Pipelines: pipes between BusyBox processes, text tools, binary data.
seq 1 1000 | grep 7 | sort -rn | head -5
seq 1 1000 | grep -c 7
printf 'b 2\na 1\nc 3\na 1\n' | sort | uniq -c | sort -k2
echo "The Quick Brown Fox" | tr 'A-Z' 'a-z' | sed 's/quick/slow/' | awk '{print $4, NF, length($0)}'
seq 1 20 | xargs -n 5 echo | cut -d' ' -f2,4
yes cookie | head -3
dd if=/dev/zero bs=1024 count=64 2>/dev/null | wc -c
seq 1 5000 | md5sum
seq 1 2000 | gzip -c | gunzip -c | tail -1
echo abc | tee /tmp/tee.out | rev && cat /tmp/tee.out
printf '%s\n' 3 1 2 | sort -n | paste -s -d+ | sed 's/^/sum=/'
head -c 65537 /dev/zero | od -A d -t x1 | tail -2
