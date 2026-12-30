# In the machine, as the user (scripts/refapps.sh): each application of the list
# out of Flathub, by its commit, as one file. Test input only.
cd /mnt/o; U=$HOME/.local/share/flatpak/repo; R=$HOME/r; ostree --repo=$R init --mode=bare-user-only
F="flatpak --user"; bad=0
while read a m c w t; do ref=app/$a/$m/stable
  $F info $ref > /dev/null 2>&1 || $F install -y --noninteractive --no-deps --no-related flathub $ref > l 2>&1 || { echo "FAILED $a $m install: $(tail -1 l)"; bad=$((bad+1)); [ $bad -ge 2 ] && break; continue; }
  [ "$($F info --show-commit $ref)" = $c ] || $F update -y --noninteractive --no-deps --no-related --commit=$c $ref > l 2>&1 || { echo "FAILED $a $m $w: $(tail -1 l)"; bad=$((bad+1)); [ $bad -ge 2 ] && break; continue; }
  ostree --repo=$R pull-local --disable-fsync $U $c > l 2>&1; ostree --repo=$R refs --delete $ref >> l 2>&1; ostree --repo=$R refs $c --create=$ref >> l 2>&1
  flatpak build-bundle --arch=$m $R $a-$w-$m.flatpak $a stable >> l 2>&1 && echo "$a $m $w $c $t $(stat -c %s $a-$w-$m.flatpak) $(ostree --repo=$R cat $c /metadata | sed -n 's/^runtime=//p')" || echo "FAILED bundle $a $m $w $(tail -1 l)"
  [ $w = old ] && $F uninstall -y --noninteractive --no-related $ref > /dev/null 2>&1
done < list
true
