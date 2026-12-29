# Namespaces as unshare, bubblewrap and arch-chroot use them.
unshare --map-root-user --mount --uts --ipc --net --pid --fork --mount-proc bash -c 'id -u; echo inside > /proc/sys/kernel/hostname; uname -n; ip -o link | wc -l; ps ax | wc -l; echo $$'; uname -n
setpriv --reuid 65534 --regid 65534 --clear-groups bash -c 'unshare -r --mount --uts bash -c "id -un; id -u; grep Cap /proc/self/status; mount -t tmpfs t /mnt; touch /mnt/x; ls /mnt; echo sub > /proc/sys/kernel/hostname; uname -n"'; uname -n; ls /mnt
b() { bwrap --ro-bind /usr /usr --symlink usr/bin /bin --symlink usr/lib /lib --symlink usr/lib /lib64 --proc /proc --dev /dev --tmpfs /tmp "$@"; }
b --unshare-all --die-with-parent bash -c 'echo pid $$; ls /; ls /dev; id; touch /usr/x; touch /tmp/x; ls /tmp; ip -o link | cut -d: -f2; grep NoNew /proc/self/status'
b --unshare-user --uid 1000 --gid 1000 --hostname box --unshare-uts bash -c 'id; uname -n; grep "^Cap[EPB]" /proc/self/status'
setpriv --reuid 65534 --regid 65534 --clear-groups bash -c 'cd /; bwrap --ro-bind / / --tmpfs /tmp --unshare-pid --proc /proc bash -c "id -u; echo \$\$; touch /etc/x; mount | grep -c ro,"'
b --unshare-pid --as-pid-1 bash -c 'echo $$'; b --chdir /tmp --setenv X y --unsetenv HOME bash -c 'pwd; echo $X $HOME.'
mkdir root; for d in usr etc; do mkdir root/$d; mount --bind /$d root/$d; done; mkdir root/{proc,sys,dev,run,tmp}; ln -s usr/bin root/bin; ln -s usr/lib root/lib; ln -s usr/lib root/lib64
mount --bind root root; arch-chroot root bash -c 'ls /; ls /proc/self/fd | wc -l; test -c /dev/null && echo null; findmnt -no FSTYPE /run'; findmnt -R root | wc -l; umount -R root
setpriv --reuid 1000 --regid 1000 --clear-groups --no-new-privs id; setpriv --dump | grep -v 'Securebits\|cap\|Cap' 
nsenter --target 1 --mount --uts uname -n
