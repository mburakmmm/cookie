#!/bin/sh
# curl and TLS: a local HTTP server (python), a local HTTPS server (python
# ssl with a fresh openssl certificate) used by curl and openssl s_client,
# then the host peer. Servers are waited for by polling (bounded) and
# stopped by PID, so the result does not depend on timing.
cd /tmp
ready() { # url [curl args...]: poll until the server answers (at most ~30 s)
	n=0; until curl -s -o /dev/null "$@" || [ $n -ge 150 ]; do sleep 0.2; n=$((n+1)); done
}
echo "hello over http" > /tmp/index.txt
python3 -m http.server 8000 --bind 127.0.0.1 >/dev/null 2>&1 & srv=$!
ready http://127.0.0.1:8000/
curl -s http://127.0.0.1:8000/index.txt
curl -s -o /dev/null -w "http %{http_code} %{size_download}\n" http://127.0.0.1:8000/index.txt
curl -s -o /dev/null -w "missing %{http_code}\n" http://127.0.0.1:8000/nope
kill $srv; wait $srv 2>/dev/null

openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 -subj /CN=localhost \
  -addext subjectAltName=DNS:localhost -keyout key.pem -out cert.pem >/dev/null 2>&1 && echo "certificate made"
cat > tls.py <<'PY'
import http.server, ssl
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        body = b"hello over tls\n"
        self.send_response(200); self.send_header("Content-Length", str(len(body))); self.end_headers()
        self.wfile.write(body)
    def log_message(self, *a): pass
s = http.server.ThreadingHTTPServer(("127.0.0.1", 8443), H)
c = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER); c.minimum_version = ssl.TLSVersion.TLSv1_3
c.load_cert_chain("cert.pem", "key.pem")
s.socket = c.wrap_socket(s.socket, server_side=True)
s.serve_forever()
PY
python3 tls.py >/dev/null 2>&1 & tls=$!
ready --cacert cert.pem https://localhost:8443/
curl -s --cacert cert.pem https://localhost:8443/ -w "tls http=%{http_version} verify=%{ssl_verify_result}\n"
curl -s https://localhost:8443/ >/dev/null 2>&1; echo "untrusted-cert curl=$?"
echo | openssl s_client -connect 127.0.0.1:8443 -servername localhost -CAfile cert.pem -verify_return_error 2>/dev/null |
  grep -E '^(New|Verify return code)' | sed 's/, Cipher is .*//'
kill $tls; wait $tls 2>/dev/null
curl -s -m 10 http://10.0.2.100/ ; echo "host-peer curl=$?"
