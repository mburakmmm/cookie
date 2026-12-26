#!/bin/sh
# Dynamic musl programs: the loader, shared libraries, TLS, dlopen, cgo Go.
echo "busybox is dynamic: $(head -c 4 /bin/busybox | od -A n -c | tr -d ' ')"
/tests/bin/dynhello
/tests/bin/gocgo a b
/tests/bin/needmissing; echo "needmissing=$?"
/tests/bin/badinterp; echo "badinterp=$?"
LD_LIBRARY_PATH=/nowhere /tests/bin/dynhello >/dev/null; echo "ld_library_path=$?"
grep -c . /proc/self/maps >/dev/null && grep -q ld-musl-$(uname -m).so.1 /proc/self/maps && echo "maps-shows-loader"
