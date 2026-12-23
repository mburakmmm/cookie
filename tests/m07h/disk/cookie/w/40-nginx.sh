#!/bin/sh
# nginx (master + worker, epoll, sendfile) serving local files.
curl -s -w ' %{http_code}\n' http://127.0.0.1/index.html
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1/missing
curl -s -o /tmp/big.got http://127.0.0.1/big.bin; wc -c < /tmp/big.got
sha256sum /tmp/big.got | cut -c1-16
sha256sum /srv/www/big.bin | cut -c1-16
# 5 rounds of 8 parallel requests; a failed request prints curl's exit code.
for r in 1 2 3 4 5; do
	for i in 1 2 3 4 5 6 7 8; do
		( curl -s -o /tmp/par.$i http://127.0.0.1/index.html || echo "round $r request $i: curl rc=$?" ) &
	done
	wait
	echo "round $r: $(cat /tmp/par.[1-8] 2>/dev/null | grep -c 'hello from nginx')/8"
	rm -f /tmp/par.[1-8]
done
