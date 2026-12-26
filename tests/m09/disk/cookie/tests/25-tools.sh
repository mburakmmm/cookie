# coreutils, findutils, tar, xz with threads, awk, sed, grep, perl.
seq 200000 | sort -R --random-source=/usr/bin/bash | sort -n --parallel=4 -S 1M | sha256sum
head -c 20000000 /usr/bin/python3.13 > big; cat /usr/bin/git /usr/bin/bash >> big; for p in md5sum sha256sum b2sum cksum; do $p < big; done
tar -C /usr/share/doc --sort=name --mtime=@0 --owner=0 --group=0 -cf t.tar bash gcc-14-base; tar -tf t.tar | wc -l; mkdir x; tar -xf t.tar -C x; diff -r x/bash /usr/share/doc/bash && echo same
xz -T4 -k -1 big; xz -dc big.xz | cmp - big && echo xz ok; gzip -k big; zcat big.gz | cmp - big && echo gzip ok
find /usr/share/perl5 -name '*.pm' -newermt 1990-01-01 | sort | wc -l; find /usr/bin -type l | wc -l
awk 'BEGIN{for(i=0;i<10;i++)s+=i*i;print s}'; perl -e 'print join(",",map{$_*2}1..5),"\n"; fork or exit 3; wait; print $?>>8,"\n"'
truncate -s 1G sparse; stat -c '%s %b' sparse; cp --sparse=always sparse s2; du -k s2; dd if=/dev/zero of=dd bs=64k count=100 oflag=dsync 2>&1 | head -2
ln big hl; stat -c %h big; mkfifo p; (echo fifo > p &); cat p; touch -d '2001-02-03 04:05:06.789 UTC' tm; stat -c %y tm; install -m 4755 /bin/true su1; stat -c %a su1
split -n 4 big sp.; cat sp.* | cmp - big && echo split ok; shred -u -n1 sp.aa; ls sp.*; df --output=fstype / /tmp /proc; stat -f -c %T / /tmp
ps -o pid= -p 1 | tr -d ' '; ps -eLf >/dev/null; echo "ps=$?"; ps -o comm= -p $$; free >/dev/null; echo "free=$?"; pgrep -x bash >/dev/null; echo "pgrep=$?"; top -b -n1 >/dev/null; echo "top=$?"; uptime >/dev/null; echo "uptime=$?"
cp /bin/sleep sl; ./sl 3 & sleep 0.2; (echo x > sl) 2>&1 | sed 's/.*: //'; truncate -s 0 sl 2>&1 | sed 's/.*: //'; kill $!; wait 2>/dev/null
cp /bin/sleep sl2; (exec 5>>sl2; ./sl2 0) 2>&1 | sed 's/.*: //'; ./sl2 0; echo "sl2=$?"
