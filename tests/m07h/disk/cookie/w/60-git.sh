#!/bin/sh
# git: object store, index, packs (gc, threads), local clone, fsck.
cd /tmp || exit 1
export GIT_AUTHOR_DATE=2026-01-01T00:00:00Z GIT_COMMITTER_DATE=2026-01-01T00:00:00Z
git config --global user.email tester@example.invalid
git config --global user.name tester
git config --global init.defaultBranch main
git init -q r && cd r && echo one > f && git add f && git commit -q -m first
echo two >> f && git commit -q -a -m second
git log --format='%H %s'
git diff --stat HEAD~1 | tail -1
git gc -q 2>&1; echo "gc status=$?"
git fsck --full 2>&1 | tail -1; echo "fsck status=$?"
git clone -q /tmp/r /tmp/r2 2>&1 && git -C /tmp/r2 log --oneline | wc -l
