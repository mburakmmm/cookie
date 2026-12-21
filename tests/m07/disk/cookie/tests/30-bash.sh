#!/bin/sh
# bash: language features, arrays, process substitution, coprocesses.
bash -c 'declare -A m=([a]=1 [b]=2); arr=(x y z); echo "${#arr[@]} ${arr[1]} ${m[b]} $(( ${m[a]} + 41 ))"'
bash -c 'diff <(printf "1\n2\n") <(printf "1\n3\n") | tail -2'
bash -c 'coproc rev; echo cookie >&"${COPROC[1]}"; exec {COPROC[1]}>&-; read -u "${COPROC[0]}" r; echo "$r"'
bash -c 'set -o pipefail; false | true; echo "pipefail=$?"; shopt -s extglob; f=abc.txt; echo "${f%.@(txt|md)}"'
bash -c 'trap "echo trapped" USR1; kill -USR1 $$; for ((i=0;i<3;i++)); do printf "%d" $i; done; echo'
bash -c 'printf -v x "%05d" 42; echo $x; [[ "foobar" =~ o+b ]] && echo "match ${BASH_REMATCH[0]}"'
bash --version | head -1 | cut -d' ' -f1-4
