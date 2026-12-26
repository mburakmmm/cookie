# dpkg replaces an installed package (fsync, rename, triggers), removes and
# installs one again; apt reads the database.
cd /cookie/debs
dpkg -i netbase_*.deb; echo "install=$?"
dpkg -r --force-depends strace 2>&1; which strace; dpkg -i strace_*.deb; which strace
dpkg-deb -c make_*.deb | awk '{print $1, $6}' | sort | sha256sum
apt-cache policy bash 2>&1 | sed -n 1,3p; apt-get check 2>&1 | tail -2
apt-get install -y --no-download make 2>&1 | tail -1
