# curl: the host on the local network, a local HTTPS server with its own CA.
curl -sS -w '%{http_code} %{size_download}\n' http://10.0.2.100/
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -keyout ca.key -out ca.pem -subj /CN=ca -days 3650 2>/dev/null
openssl req -newkey rsa:2048 -nodes -keyout s.key -out s.csr -subj /CN=localhost 2>/dev/null
openssl x509 -req -in s.csr -CA ca.pem -CAkey ca.key -CAcreateserial -days 3650 -extfile <(echo subjectAltName=DNS:localhost) -out s.pem 2>/dev/null; openssl verify -CAfile ca.pem s.pem
head -c 3000000 /usr/bin/git > big.bin
python3 - <<'P' &
import http.server, ssl
h = http.server.ThreadingHTTPServer(("127.0.0.1", 8443), type("H", (http.server.SimpleHTTPRequestHandler,), {"log_message": lambda *a: None}))
c = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER); c.load_cert_chain("s.pem", "s.key"); h.socket = c.wrap_socket(h.socket, server_side=True); h.serve_forever()
P
for i in $(seq 80); do curl -s --cacert ca.pem https://localhost:8443/ >/dev/null && break; sleep 0.1; done
curl -sS --cacert ca.pem -o got -w '%{http_code} %{ssl_verify_result} %{size_download}\n' https://localhost:8443/big.bin; cmp got big.bin && echo same
curl -sS https://localhost:8443/ 2>&1 | head -1; echo "untrusted=${PIPESTATUS[0]}"
curl -sS --cacert ca.pem --parallel --parallel-max 8 $(for i in $(seq 8); do echo "-o p$i https://localhost:8443/big.bin"; done); sha256sum p? | cut -c1-12 | sort -u | wc -l
curl -sS --cacert ca.pem -r 100-199 https://localhost:8443/big.bin | wc -c; curl -sS --max-time 1 http://10.0.2.77/ 2>&1 | sed 's/after [0-9]* ms/after N ms/'
echo | openssl s_client -connect localhost:8443 -CAfile ca.pem 2>/dev/null | grep -E '^(Verify|Verification)|Protocol *:|^New' ; kill %1; wait 2>/dev/null; true
