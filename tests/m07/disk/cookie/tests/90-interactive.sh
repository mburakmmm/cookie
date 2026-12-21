#!/bin/sh
# Interactive bash on the console, fed by scripts/feed.py: prompt, history,
# job control (^Z, jobs, bg, kill %1), exit status.
echo "INTERACTIVE READY"
setsid -c env PS1='bash$ ' HISTFILE=/dev/null bash --norc --noprofile -i
echo "interactive bash exit=$?"
