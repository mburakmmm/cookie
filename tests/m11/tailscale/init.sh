#!/busybox sh
# One of two machines on a cable: a runs the control server (Headscale) and is
# a node, b is another node. Unmodified programs; nothing leaves the cable.
export PATH=/bin HOME=/root TERM=dumb
/busybox mkdir -p /bin /proc /sys /dev /run /tmp /root /var/lib/tailscale /etc/headscale; /busybox --install -s /bin
mount -t proc p /proc; mount -t sysfs s /sys; mount -t devtmpfs d /dev 2>/dev/null; mount -t tmpfs t /run; mount -t tmpfs t /tmp
who=$(sed 's/.*machine=\([ab]\).*/\1/' /proc/cmdline); case $who in a) ip=10.5.0.1;; *) ip=10.5.0.2;; esac
hostname "node$who"; ip link set lo up; ip addr add $ip/24 dev eth0; ip link set eth0 up
echo "== START $who $(uname -r)"
part() { echo "-- $*"; }
bye() { echo "== END"; sync; poweroff -f; sleep 9; }
try() { n=$1; shift; while [ $n -gt 0 ]; do "$@" >/tmp/try 2>&1 && return 0; n=$((n - 1)); sleep 0.5; done; echo "gave up: $*"; tail -3 /tmp/try; return 1; }
if [ $who = a ]; then
  cat > /etc/headscale/config.yaml <<X
server_url: http://10.5.0.1:8080
listen_addr: 10.5.0.1:8080
metrics_listen_addr: 127.0.0.1:9090
noise: {private_key_path: /var/lib/noise.key}
prefixes: {v4: 100.64.0.0/10, v6: "fd7a:115c:a1e0::/48", allocation: sequential}
derp: {server: {enabled: true, region_id: 999, region_code: own, region_name: own, stun_listen_addr: "10.5.0.1:3478", private_key_path: /var/lib/derp.key, automatically_add_embedded_derp_region: false}, urls: [], paths: [/etc/headscale/derp.yaml], auto_update_enabled: false}
database: {type: sqlite, sqlite: {path: /var/lib/hs.sqlite, write_ahead_log: true}}
dns: {magic_dns: false, override_local_dns: false, base_domain: cookie.test}
unix_socket: /run/headscale.sock
unix_socket_permission: "0770"
disable_check_updates: true
log: {level: info}
X
  cat > /etc/headscale/derp.yaml <<X
regions:
  900: {regionid: 900, regioncode: here, regionname: here, nodes: [{name: "900a", regionid: 900, hostname: 10.5.0.1, ipv4: 10.5.0.1, stunport: 3478, stunonly: false, derpport: 8080, insecurefortests: true}]}
X
  headscale serve >/tmp/hs.log 2>&1 &
  try 60 headscale users create cookie || { tail -20 /tmp/hs.log; bye; }
  key=$(headscale preauthkeys create -u 1 --reusable -e 1h -o json 2>/tmp/err | sed -n 's/.*"key": *"\([^"]*\)".*/\1/p')
  [ -n "$key" ] || { cat /tmp/err; bye; }
  mkdir /tmp/www; echo "$key" > /tmp/www/key; echo "from a" > /tmp/www/hello; head -c 20000000 /dev/urandom > /tmp/www/big; (cd /tmp/www; sha256sum big > sum)
  web /tmp/www 10.5.0.1:81 &
fi
part device
ls -l /dev/net/tun | cut -c1-10
export TS_DEBUG_USE_DERP_HTTP=1
tailscaled --state=mem: --socket=/run/ts.sock --port=41641 >/tmp/ts.log 2>&1 &
ts() { tailscale --socket=/run/ts.sock "$@"; }
try 240 wget -qO /tmp/key http://10.5.0.1:81/key || bye
part up
ts up --login-server=http://10.5.0.1:8080 --auth-key="$(cat /tmp/key)" --netfilter-mode=off --accept-dns=false --hostname=node$who --timeout=25s >/tmp/up 2>&1; echo "up $?"; sed 's/hskey[^ ]*/KEY/g' /tmp/up | head -5
grep -q "doesn.t appear to be running" /tmp/up && { grep -v ootstrapDNS /tmp/ts.log | tail -60 | cut -c1-240; bye; }
other() { ts status --json 2>/dev/null | sed -n '/"Peer"/,$p' | sed -n 's/.*"\(100\.[0-9.]*\)".*/\1/p' | head -1 | grep .; }
try 40 other; peer=$(other)
[ -n "$peer" ] || { sed "s/hskey[^ ]*/KEY/g" /tmp/ts.log | tail -45 | cut -c1-260; [ $who = b ] || tail -15 /tmp/hs.log | cut -c1-260; bye; }
echo "me $(ts ip | tr '\n' ' ') peer $peer"
part interface
ip addr show tailscale0 | grep -v link-local | grep -v fe80 | sed 's/^[0-9]*://'
ip route | grep -v eth0; cat /sys/class/net/tailscale0/tun_flags
part ping
try 40 ts ping --c 1 --timeout 1s "$peer"; sed 's/ in [0-9.]*ms//; s/^/  /' /tmp/try | tail -1
ping -c 1 -W 2 "$peer" >/dev/null; ping -c 3 -W 2 "$peer" | grep received
ping -c 1 -W 1 "$peer" >/dev/null || { sed "s/hskey[^ ]*/KEY/g" /tmp/ts.log | grep -vE 'RATELIMIT|logtail' | cut -c1-260 | head -120; cat /sys/class/net/tailscale0/statistics/[rt]x_packets /sys/class/net/eth0/statistics/[rt]x_packets; bye; }
[ $who = a ] && { web /tmp/www "$(ts ip -4):80" "[$(ts ip -6)]:80" & touch /tmp/www/ready; }
if [ $who = b ]; then
  part http
  try 60 wget -qO /dev/null http://10.5.0.1:81/ready; try 20 wget -qO /dev/null "http://$peer/hello"
  wget -qO - "http://$peer/hello"
  t=$(cut -d' ' -f1 /proc/uptime | tr -d .); wget -qO /tmp/big "http://$peer/big"; e=$?; u=$(cut -d' ' -f1 /proc/uptime | tr -d .)
  wget -qO /tmp/sum "http://$peer/sum"; (cd /tmp; echo "big $e $(sha256sum -c sum 2>&1)"); echo "[speed] $((20000 * 100 / (u - t + 1))) kB/s"
  part six
  p6=$(ts status --json | sed -n '/"Peer"/,$p' | sed -n 's/.*"\(fd7a:[0-9a-f:]*\)".*/\1/p' | head -1); wget -qO - "http://[$p6]/hello"
  part down
  ts down; echo "down $?"; ip addr show tailscale0 | grep -c 'inet 100'; wget -T 2 -qO - "http://$peer/hello" 2>&1 | head -1
  ts up --login-server=http://10.5.0.1:8080 --netfilter-mode=off --accept-dns=false --hostname=nodeb --timeout=30s; echo "up $?"
  try 20 wget -T 2 -qO - "http://$peer/hello"; cat /tmp/try
  wget -T 2 -qO /dev/null http://10.5.0.1:82/ 2>/dev/null
else
  web once 10.5.0.1:82
fi
part end
grep -iE 'panic|fatal|not supported|operation not|EINVAL|invalid argument|ENOSYS|not implemented' /tmp/ts.log /tmp/hs.log 2>/dev/null | cut -c1-220 | sort | uniq -c | head -20
[ -n "$(ts ip -6)" ] && ! ip addr show tailscale0 | grep -q "inet6 fd7a" && grep -iE "v6|ip6|router|fd7a" /tmp/ts.log | cut -c1-240 | head -20
[ -z "$(sed -n 's/.*\(verbose\).*/\1/p' /proc/cmdline)" ] || tail -80 /tmp/ts.log | cut -c1-240
kill %1 2>/dev/null; bye
