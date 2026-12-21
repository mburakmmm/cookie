#!/bin/sh
# Go: the stock static binary and the dynamic cgo one, on Alpine's musl.
/cookie/bin/gohello alpine
echo "gohello=$?"
/cookie/bin/gocgo alpine
