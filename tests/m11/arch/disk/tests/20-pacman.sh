# pacman itself: what is installed, checked file by file; a package installed
# from its file with its signature, from a repository, and taken off.
pacman -Q | wc -l; pacman -Qi bash | grep '^Name\|^Licen'; pacman -Qo /usr/bin/ls | cut -d' ' -f1-5
pacman -Qkk 2>&1 | grep -v ', 0 altered\| 0 missing files' | sort | head -40
ls /cookie/pk | grep -c 'sig$'
pacman --noconfirm --noprogressbar -U /cookie/pk/lua5*.pkg.tar.??? /cookie/pk/lua5*.pkg.tar.???? 2>/dev/null | grep -v '\[?25\|size\|Size' ; pacman -Q lua54
lua5.4 -e 'print(_VERSION, 2^53, string.format("%5.2f", math.pi))'
pacman -Qkk lua54; pacman --noconfirm -R lua54 | grep -v '\[?25\|ize'; pacman -Q lua54; ls /usr/bin/lua5.4
mkdir repo; cp /cookie/pk/jq-* /cookie/pk/oniguruma-* repo; (cd repo; repo-add -q test.db.tar.gz *.pkg.tar.xz *.pkg.tar.zst 2>&1 | grep -v 'No such\|not found'); ls repo | grep -c '^test'
chmod 755 /root /root/w; sed -e '/^\[/,$d' /etc/pacman.conf > conf; printf '[options]\nHoldPkg = pacman glibc\nArchitecture = auto\nSigLevel = Required DatabaseOptional\nLocalFileSigLevel = Required\nDownloadUser = alpm\n[test]\nServer = file:///root/w/repo\n' >> conf
pacman --config conf -Sy 2>&1 | grep -v '\[?25' | sed 's/[0-9.]* [KMG]*iB.*//'; pacman --config conf -Ss jq | sed 's/ [0-9].*//'
pacman --config conf --noconfirm --noprogressbar -S jq 2>&1 | grep -v '\[?25\|ize' ; echo '{"a":[1,2,{"b":null}]}' | jq -c '.a[2]'
pacman --config conf --noconfirm -Rs jq > /dev/null; pacman -Q jq oniguruma
pacman -Qk 2>/dev/null | grep -v " 0 missing" | wc -l
