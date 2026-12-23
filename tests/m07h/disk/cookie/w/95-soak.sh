#!/bin/sh
# Leak soak (M07H exit): the workloads' kernel paths in a loop (fork/exec,
# pipes, ssh with a pty and SCM_RIGHTS, scp, nginx sendfile over epoll,
# python multiprocessing on shared memory and shared futexes, tmux ptys).
# Descriptors held by every process (/proc/<pid>/fd; compared), ptys in use
# (/proc/sys/kernel/pty/nr) and processes are sampled after a warm-up
# iteration and at the end; any growth is a leak. Memory figures differ by
# nature between kernels and are printed as INFO (not compared), as is
# /proc/sys/fs/file-nr (Linux releases struct files lazily: delayed fput).
N=12
o="-o BatchMode=yes -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=/root/.ssh/known_hosts -i /root/.ssh/id_ed25519"
head -c 50000 /srv/www/big.bin > /tmp/soak.src
export TERM=xterm
one() {
	for j in 1 2 3 4 5 6 7 8 9 10; do /bin/true; done
	seq 2000 | sort -rn | head -1 > /dev/null
	ssh -tt $o root@127.0.0.1 'echo x' > /dev/null 2>&1
	scp -q $o /tmp/soak.src root@127.0.0.1:/tmp/soak.dst || echo "scp failed"
	curl -s -o /tmp/soak.got http://127.0.0.1/big.bin || echo "curl failed"
	python3 -c 'import multiprocessing as mp
with mp.Pool(2) as p: assert sum(p.map(abs, range(50))) == 1225' || echo "pool failed"
	tmux -f /dev/null new-session -d -s s 'sleep 0' 2>/dev/null; tmux kill-server 2>/dev/null
}
fdmap() { # pid comm fds, one line per process (long-lived daemons)
	for d in /proc/[0-9]*; do
		n=$(ls "$d/fd" 2>/dev/null | wc -l)
		echo "${d#/proc/} $(cat "$d/comm" 2>/dev/null) $n"
	done | sort -n
}
procs() { for d in /proc/[0-9]*; do echo "${d#/proc/} $(cat "$d/comm" 2>/dev/null)"; done | grep -v ' \(ls\|cat\|grep\|sort\|awk\|sh\|wc\|sleep\)$'; }
settle() { # sessions and workers finish exiting: the process list is stable for 1 s (at most 20 s)
	n=0; procs > /tmp/soak.ps.a
	while [ $n -lt 20 ]; do
		sleep 1; procs > /tmp/soak.ps.b
		cmp -s /tmp/soak.ps.a /tmp/soak.ps.b && break
		mv /tmp/soak.ps.b /tmp/soak.ps.a; n=$((n + 1))
	done
}
sample() {
	settle
	procs > /tmp/soak.ps.$1
	fdmap > /tmp/soak.fd.$1
	read -r nr _ < /proc/sys/fs/file-nr
	f=$(awk '{n += $3} END {print n}' /tmp/soak.fd.$1)
	read -r t < /proc/sys/kernel/pty/nr
	p=$(ls /proc | grep -c '^[0-9]')
	m=$(awk '/^MemFree:/ {print $2}' /proc/meminfo)
	echo "$f $t $p $m $nr"
}
one
set -- $(sample 1); f1=$1 t1=$2 p1=$3 m1=$4 n1=$5
i=1; while [ $i -lt $N ]; do one; i=$((i + 1)); done
set -- $(sample 2); f2=$1 t2=$2 p2=$3 m2=$4 n2=$5
cmp -s /tmp/soak.src /tmp/soak.dst && echo "soak scp: identical"
[ "$(sha256sum < /tmp/soak.got)" = "$(sha256sum < /srv/www/big.bin)" ] && echo "soak curl: identical"
echo "soak iterations=$N"
echo "soak fds delta=$((f2 - f1))"
echo "soak ptys delta=$((t2 - t1))"
echo "soak procs delta=$((p2 - p1))"
echo "INFO soak fds=$f1->$f2 file-nr=$n1->$n2 ptys=$t1->$t2 procs=$p1->$p2 memfree_kb=$m1->$m2"
grown=$(awk 'NR == FNR {a[$1] = $3; next} ($1 in a) && a[$1] != $3 {print $1}' /tmp/soak.fd.1 /tmp/soak.fd.2)
for p in $grown; do
	echo "INFO soak fd growth pid=$p $(cat /proc/$p/comm 2>/dev/null) $(grep "^$p " /tmp/soak.fd.1 | cut -d' ' -f3)->$(grep "^$p " /tmp/soak.fd.2 | cut -d' ' -f3)"
	ls -l /proc/$p/fd 2>/dev/null | awk -v p=$p '/->/ {print "INFO pid=" p " fd " $(NF-2) " -> " $NF}'
done
awk 'NR == FNR {a[$1] = 1; next} !($1 in a) {print "INFO soak new process pid=" $1 " " $2}' /tmp/soak.ps.1 /tmp/soak.ps.2
