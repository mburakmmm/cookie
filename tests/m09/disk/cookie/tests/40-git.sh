# Git: repository work, a pack, hooks, clones by path, file:// and HTTP.
export GIT_AUTHOR_NAME=c GIT_AUTHOR_EMAIL=c@x GIT_COMMITTER_NAME=c GIT_COMMITTER_EMAIL=c@x GIT_AUTHOR_DATE='1797000000 +0000' GIT_COMMITTER_DATE='1797000000 +0000' GIT_CONFIG_GLOBAL=/dev/null
git --version; git init -q -b main r; cd r; cp -r /usr/share/perl5/Debconf .; git add .; git commit -qm one; git rev-parse HEAD
printf '#!/bin/sh\necho hook ran\n' > .git/hooks/pre-commit; chmod +x .git/hooks/pre-commit
git switch -qc b; echo 1 > f; git add f; git commit -qm two; git switch -q main; echo 2 > g; git add g; git commit -qm three; git merge -q --no-edit b 2>&1; git log --no-color --format='%h %s' --graph
for i in $(seq 40); do echo $i >> f; git commit -qam "c$i" >/dev/null 2>&1; done; git gc -q; git count-objects -v | grep -E 'in-pack|packs'; git fsck --full 2>&1 | tail -1; git rev-parse HEAD
git grep -c sub | wc -l; git stash list; echo z >> f; git stash -q; git stash pop -q; git diff --stat | tail -1; git checkout -q -- f; git bisect start -q HEAD HEAD~20 >/dev/null; git bisect run sh -c 'test $(wc -l < f) -lt 30' | grep 'is the first' | cut -c1-12; git bisect reset >/dev/null 2>&1
cd ..; git clone -q r c1; git clone -q file://$PWD/r c2; git clone -q --bare r web/r.git; git -C web/r.git update-server-info
(cd web && exec python3 -m http.server --bind 127.0.0.1 8011) >/dev/null 2>&1 & for i in $(seq 50); do curl -s http://127.0.0.1:8011/ >/dev/null && break; sleep 0.1; done
git clone -q http://127.0.0.1:8011/r.git c3; for c in c1 c2 c3; do git -C $c rev-parse HEAD; done; kill %1; wait 2>/dev/null
git -C c1 worktree add -q ../wt HEAD~3; git -C wt log -1 --format=%s; git -C c1 submodule status; echo "git=$?"
