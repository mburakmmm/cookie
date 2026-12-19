#!/bin/sh
echo "busybox sh at EL0"
x=6; y=7; echo "arith $((x * y))"
for i in 1 2 3; do printf "%s," "$i"; done; echo
f() { echo "fn $1 $#"; return 4; }; f a b; echo "rc $?"
case "cookie" in c*) echo case-ok ;; *) echo case-bad ;; esac
v=$(echo sub | tr a-z A-Z); echo "subst $v"
( exit 5 ); echo "subshell $?"
cat <<END
heredoc $x
END
