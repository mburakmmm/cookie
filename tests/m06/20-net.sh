#!/bin/sh
# Network: interface configuration (ifconfig/route ioctls), sockets, a host
# peer through QEMU guestfwd, DNS through a fixture, BusyBox clients.
ifconfig eth0 | grep -oE 'inet addr:[0-9.]+|Mask:[0-9.]+' | tr '\n' ' '; echo
route -n | awk 'NR > 2 { print $1, $2, $3, $NF }'
/tests/bin/nettest
echo "hello through nc" | nc 10.0.2.100 7
