#!/bin/sh
# M07 host peer behind QEMU guestfwd (10.0.2.100:80): read the whole HTTP
# request (up to the blank line) before answering, so the connection closes
# cleanly instead of being reset with unread data.
while IFS= read -r line; do
	case "$line" in "" | "$(printf '\r')") break ;; esac
done
printf 'HTTP/1.0 200 OK\r\nContent-Length: 10\r\n\r\nhost-peer\n'
