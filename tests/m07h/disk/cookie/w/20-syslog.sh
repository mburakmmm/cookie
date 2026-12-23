#!/bin/sh
# syslogd receives over /dev/log (AF_UNIX datagram) and writes the file.
logger -t m07h "hello syslog"
for i in 1 2 3 4 5; do grep -q 'm07h: hello syslog' /var/log/messages && break; sleep 1; done
grep -c 'm07h: hello syslog' /var/log/messages
