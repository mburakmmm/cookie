#!/bin/sh
# IPv6: link-local (EUI-64) and SLAAC addresses from QEMU's router
# advertisement, ::1, TCP and UDP over IPv6, dual-stack listeners with
# IPv4-mapped peers, IPV6_V6ONLY, scope ids and sockaddr_in6 sizes.
for i in $(seq 1 100); do
	grep -q '^fec0.* 00 *eth0$' /proc/net/if_inet6 && grep -q '^fe80.* 80 *eth0$' /proc/net/if_inet6 && break
	sleep 0.1
done
echo "if_inet6:"; sort /proc/net/if_inet6 | sed 's/^/  /'
ip -6 addr show | sed -E 's/(valid|preferred)_lft [0-9]+sec/\1_lft Nsec/g; s/^/  /'
ip -6 route show | sed -E 's/expires [0-9]+sec/expires Nsec/; s/^/  /'
python3 - <<'P'
import socket, errno, os
ll = sl = None
for l in open('/proc/net/if_inet6'):
    a, idx, plen, scope, flags, dev = l.split()
    h = ':'.join(a[i:i + 4] for i in range(0, 32, 4))
    if dev == 'eth0' and a.startswith('fe80'):
        ll = socket.inet_ntop(socket.AF_INET6, socket.inet_pton(socket.AF_INET6, h))
    if dev == 'eth0' and a.startswith('fec0'):
        sl = socket.inet_ntop(socket.AF_INET6, socket.inet_pton(socket.AF_INET6, h))
print("link-local", ll, "slaac", sl)
def err(f):
    try:
        f()
        return "ok"
    except OSError as e:
        return errno.errorcode.get(e.errno, str(e))
s = socket.socket(socket.AF_INET6, socket.SOCK_STREAM)
print("default v6only", s.getsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY))
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(('::', 7070))
s.listen(8)
print("listener", s.getsockname())
print("v6only after bind:", err(lambda: s.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)))
for dst, fam in (('::1', socket.AF_INET6), ('127.0.0.1', socket.AF_INET), (sl, socket.AF_INET6), ((ll, 7070, 0, 2), socket.AF_INET6)):
    c = socket.socket(fam, socket.SOCK_STREAM)
    c.connect(dst if isinstance(dst, tuple) else (dst, 7070))
    a, peer = s.accept()
    c.sendall(b"ping6")
    got = a.recv(16)
    loc = c.getsockname()
    print("connect", dst if isinstance(dst, str) else "link-local%eth0", "peer seen as", peer[0], "scope", peer[3] if len(peer) > 3 else "-",
          "local port ok" if peer[1] == loc[1] else "PORT MISMATCH", got)
    a.close(); c.close()
# IPv4 on 0.0.0.0 blocks a dual-stack :: bind, not a V6ONLY one.
u4 = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); u4.bind(('0.0.0.0', 7071))
u6 = socket.socket(socket.AF_INET6, socket.SOCK_DGRAM)
print("dual :: next to 0.0.0.0:", err(lambda: u6.bind(('::', 7071))))
u6o = socket.socket(socket.AF_INET6, socket.SOCK_DGRAM)
u6o.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)
print("v6only :: next to 0.0.0.0:", err(lambda: u6o.bind(('::', 7071))))
print("v6only sendto IPv4-mapped:", err(lambda: u6o.sendto(b"x", ('::ffff:127.0.0.1', 7071))))
# UDP over ::1 and to the SLAAC address.
for dst in ('::1', sl):
    c = socket.socket(socket.AF_INET6, socket.SOCK_DGRAM)
    c.sendto(b"dgram6", (dst, 7071))
    d, src = u6o.recvfrom(64)
    print("udp", dst, d, "from own address" if src[0] == dst else src[0])
# Scope ids: a link-local address needs one; an unknown one is ENODEV.
b = socket.socket(socket.AF_INET6, socket.SOCK_DGRAM)
print("bind link-local no scope:", err(lambda: b.bind((ll, 0))))
print("bind link-local scope 99:", err(lambda: b.bind((ll, 0, 0, 99))))
print("bind link-local scope 2:", err(lambda: b.bind((ll, 0, 0, 2))), b.getsockname()[3])
print("bind address not ours:", err(lambda: socket.socket(socket.AF_INET6, socket.SOCK_DGRAM).bind(('fec0::1234', 0))))
print("AF_INET address on AF_INET6:", err(lambda: socket.socket(socket.AF_INET6).connect(('127.0.0.1', 7070))))
v = socket.socket(socket.AF_INET6, socket.SOCK_STREAM)
v.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)
v.bind(('::', 7072)); v.listen(1)
def conn(fam, a):
    c = socket.socket(fam, socket.SOCK_STREAM)
    c.settimeout(2)
    c.connect(a)
    c.close()
print("v6only listener, IPv4 connect:", err(lambda: conn(socket.AF_INET, ('127.0.0.1', 7072))))
print("v6only listener, ::1 connect:", err(lambda: conn(socket.AF_INET6, ('::1', 7072))))
P
# Addresses that are given, and IPv6 switched off and on again.
lft() { sed -E 's/(valid|preferred)_lft [0-9]+sec/\1_lft Nsec/g; s/^/  /'; }
ip -6 addr add fd12::1/64 dev eth0; echo "add: $?"
ip -6 addr add fd12::1/64 dev eth0 2>&1; echo "again: $?"
for i in $(seq 1 50); do ip -6 addr show dev eth0 | grep -q tentative || break; sleep 0.1; done
ip -6 addr show dev eth0 | grep -A1 fd12 | lft
ping -6 -c 1 -W 2 fd12::1 | grep -o '1 packets received'
ip -6 addr del fd12::1/64 dev eth0; echo "del: $?"
ip -6 addr del fd12::1/64 dev eth0 2>&1; echo "again: $?"
c=/proc/sys/net/ipv6/conf/eth0
echo 1 > $c/disable_ipv6; echo "off: $(grep -c eth0 /proc/net/if_inet6) $(ip -6 route show dev eth0 | wc -l)"
ip -6 addr add fd12::3/64 dev eth0 2>&1; echo "add while off: $?"
echo 2001:db8::77 > $c/stable_secret; echo "mode $(cat $c/addr_gen_mode)"
echo 0 > $c/disable_ipv6
for i in $(seq 1 100); do grep -q '^fec0.* 00 *eth0$' /proc/net/if_inet6 && break; sleep 0.1; done
echo "on: $(grep -c '^fec0' /proc/net/if_inet6) $(grep -c '^fe80' /proc/net/if_inet6), made from the hardware address: $(grep -c fffe /proc/net/if_inet6)"
