# Run by cookie.service on an Arch Linux that systemd has started.
export PATH=/usr/bin HOME=/root LANG=C.UTF-8 SYSTEMD_COLORS=0 SYSTEMD_PAGER= SYSTEMD_URLIFY=0
r() { systemd-run --quiet --collect --wait --pipe "$@"; echo "= $?"; }
{
systemctl list-units --failed --no-legend --plain | awk '{ print $1 }'
systemctl list-units --type=service --state=running --no-legend --plain | awk '{ print $1 }' | grep -v getty@tty1 | sort # (Cookie has no virtual consoles)
echo "-- limits"
r -p MemoryMax=64M -p TasksMax=20 -p CPUWeight=50 bash -c 'cd /sys/fs/cgroup$(cut -d: -f3 /proc/self/cgroup); cat memory.max pids.max cpu.weight'
r -p MemoryMax=20M -p MemorySwapMax=0 python3 -c 'x = bytearray(60 << 20)' 
r -p RuntimeMaxSec=1 sleep 30
echo "-- sandboxes"
r -p PrivateTmp=yes -p ProtectSystem=strict -p ProtectHome=yes bash -c 'touch /etc/x; touch /tmp/x && ls /tmp; ls /root | wc -l'
r -p PrivateDevices=yes -p PrivateNetwork=yes -p NoNewPrivileges=yes bash -c 'ls /dev | grep -v core | tr "\n" " "; ip -o link | wc -l; grep NoNew /proc/self/status'
r -p DynamicUser=yes -p StateDirectory=thing bash -c 'test $(id -u) -ge 61184 && echo dynamic; ls -ld /var/lib/thing/ | cut -c1-10; touch /var/lib/thing/a && echo written'
r -p SystemCallFilter=~mkdirat -p SystemCallErrorNumber=EPERM mkdir /run/no
r -p CapabilityBoundingSet=CAP_CHOWN grep CapBnd /proc/self/status
r -p PrivateUsers=yes -p ProtectKernelTunables=yes -p ProtectControlGroups=yes bash -c 'cat /proc/self/uid_map | wc -l; echo 1 > /proc/sys/kernel/hostname; mkdir /sys/fs/cgroup/x'
r -p RestrictNamespaces=yes unshare -U true
r -p User=nobody -p WorkingDirectory=/tmp bash -c 'id -un; pwd; echo x > /etc/passwd'
echo "-- services"
cat > /run/systemd/system/again.service <<'U'
[Service]
Type=notify
NotifyAccess=all
ExecStart=/bin/bash -c 'echo started; systemd-notify --ready --status=up; if test -e /run/again; then exec sleep 100; fi; touch /run/again; exit 3'
Restart=on-failure
RestartSec=100ms
WatchdogSec=30
U
systemctl daemon-reload; systemctl start again; sleep 1; systemctl show again -p ActiveState -p NRestarts -p StatusText -p Result
systemctl stop again; systemctl is-active again; journalctl -u again -o cat --no-pager | grep started
systemd-run --quiet --on-active=300ms --timer-property=AccuracySec=10ms --unit=later bash -c 'echo later > /run/later'; sleep 1; cat /run/later
cat > /run/systemd/system/echo.socket <<'U'
[Socket]
ListenStream=/run/echo.sock
Accept=yes
U
cat > /run/systemd/system/echo@.service <<'U'
[Service]
StandardInput=socket
ExecStart=/bin/bash -c 'read l; echo "you said $l"'
U
systemctl daemon-reload; systemctl start echo.socket; python3 -c 'import socket; s = socket.socket(1); s.connect("/run/echo.sock"); s.send(b"hello\n"); print(s.recv(99))'
cat > /run/systemd/system/seen.path <<'U'
[Path]
PathExists=/run/look
U
cat > /run/systemd/system/seen.service <<'U'
[Service]
Type=oneshot
ExecStart=/bin/bash -c 'rm /run/look; echo seen > /run/seen'
U
systemctl daemon-reload; systemctl start seen.path; touch /run/look; for i in {1..100}; do [ -s /run/seen ] && break; sleep 0.2; done; cat /run/seen; ls /run/look
echo "-- others"
echo "a line" | systemd-cat -t mine; logger -t mine "another"; journalctl --sync; journalctl -t mine -o cat --no-pager
hostnamectl hostname; timedatectl show -p Timezone -p CanNTP; loginctl list-sessions --no-legend | wc -l
busctl --no-legend --list | grep -c '^org.freedesktop'
busctl get-property org.freedesktop.systemd1 /org/freedesktop/systemd1 org.freedesktop.systemd1.Manager Virtualization | cut -c1-2
udevadm settle; udevadm trigger --action=change /dev/null && udevadm settle && echo settled; udevadm info -q property /dev/null | grep -v ID_FOR
systemd-tmpfiles --create --prefix=/run/lock; systemd-detect-virt -c; systemctl is-system-running
systemd-nspawn --version | head -1 | cut -c1-7
} > /run/out 2>&1
echo; echo "== START"; cat /run/out; echo "== END"
systemctl poweroff --no-block
