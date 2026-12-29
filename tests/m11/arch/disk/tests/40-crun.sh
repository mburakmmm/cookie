# A container by crun: namespaces, a control group with limits, seccomp,
# dropped capabilities, a read-only root.
crun --version | grep -v commit | head -1; mkdir -p c/rootfs; for d in usr etc proc sys dev tmp; do mkdir c/rootfs/$d; done; ln -s usr/bin c/rootfs/bin; ln -s usr/lib c/rootfs/lib; ln -s usr/lib c/rootfs/lib64
cd c; crun spec
python - <<'P'
import json
c = json.load(open("config.json"))
c["process"]["terminal"] = False
c["process"]["args"] = ["bash", "-c", "id; uname -n; echo pid $$; ls /; grep 'Cap[EPB]\\|NoNew\\|^Seccomp' /proc/self/status; cat /proc/self/cgroup; touch /x; cat /sys/fs/cgroup/pids.max /sys/fs/cgroup/memory.max; printf '%s' 'import os, time\\nn = 0\\ntry:\\n while True:\\n  if os.fork() == 0: time.sleep(9); os._exit(0)\\n  n += 1\\nexcept OSError as e: print(n, e.errno)\\n' | sed 's/\\\\n/\\n/g' > /tmp/f; mkdir /tmp/d; echo $?; chmod 700 /tmp/d; echo $?; ip -o link | cut -d: -f2; exec python /tmp/f"]
c["mounts"].append({"destination": "/usr", "type": "bind", "source": "/usr", "options": ["bind", "ro"]})
c["mounts"].append({"destination": "/tmp", "type": "tmpfs", "source": "tmpfs", "options": ["nosuid", "size=1m"]})
c["linux"]["resources"] = {"memory": {"limit": 64 << 20}, "pids": {"limit": 6}, "cpu": {"quota": 50000, "period": 100000}}
c["linux"]["seccomp"] = {"defaultAction": "SCMP_ACT_ALLOW", "syscalls": [{"names": ["chmod", "fchmodat", "fchmodat2"], "action": "SCMP_ACT_ERRNO", "errnoRet": 1}]}
json.dump(c, open("config.json", "w"))
P
crun --cgroup-manager=cgroupfs run one 2>&1; echo "status $?"; ls /sys/fs/cgroup | grep -c one
sed -i 's/"args": \[.*sleep 1.*\]\(.*\)/&/' config.json; python - <<'P'
import json
c = json.load(open("config.json")); c["process"]["args"] = ["sleep", "100"]; json.dump(c, open("config.json", "w"))
P
crun --cgroup-manager=cgroupfs run -d two < /dev/null > out 2>&1; echo "status $?"; cat out; crun list | awk '{ print $1, $3 }'; crun exec two bash -c 'echo in; cat /proc/1/comm'; crun pause two; crun state two | grep '"status"'; crun resume two; crun state two | grep '"status"'
crun kill two KILL; sleep 0.5; crun state two | grep '"status"'; crun delete two; crun list | wc -l
