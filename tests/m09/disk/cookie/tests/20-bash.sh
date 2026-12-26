# Bash: job control pieces, arrays, coprocesses, traps, process substitution.
echo "${BASH_VERSION%%(*} $BASH_VERSINFO"
declare -A m=([a]=1 [b]=2); for k in $(printf '%s\n' "${!m[@]}" | sort); do echo "$k=${m[$k]}"; done
a=({1..5}); echo "${a[@]:1:3} ${#a[@]}"; printf -v s '%05d' 42; echo $s; [[ abc123 =~ ([a-z]+)([0-9]+) ]] && echo "${BASH_REMATCH[@]}"
coproc C { while read -r l; do echo "got $l"; done; }; echo hi >&${C[1]}; read -r r <&${C[0]}; echo "$r"; eval "exec ${C[1]}>&-"; wait $C_PID; echo "coproc=$?"
diff <(seq 3) <(seq 4); paste <(seq 3) <(seq 4 6)
trap 'echo usr1' USR1; kill -USR1 $$; trap 'echo exit trap' EXIT
for i in 3 1 2; do (sleep 0.$i; exit $i) & done; wait -n; echo "first=$?"; wait
( ulimit -n 20; ulimit -n ); ( ulimit -v 200000; echo limited )
set -o pipefail; false | true; echo "pipefail=$?"; echo "${PIPESTATUS[@]}"
shopt -s extglob globstar
mkdir -p d/e/f; touch d/x.c d/e/y.c d/e/f/z.h; echo **/*.@(c|h)
timeout 0.2 sleep 5; echo "timeout=$?"; { (kill -SEGV $BASHPID); echo "segv=$?"; } 2>&1 | sed -E 's/: +[0-9]+ Seg/: N Seg/'
script -qec 'echo tty: $(tty | sed "s/[0-9]*$/N/"); stty size' /dev/null < /dev/null | tr -d '\r'
bash -ic 'sleep 9 & jobs; kill %1; wait %1; echo $?' 2>&1 | grep -v 'no job control\|cannot set terminal' | sed 's/\[1\] [0-9]*$/[1] N/; s/\[[0-9]*: /[N: /'
