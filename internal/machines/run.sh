# run.sh KIND NAME: a tab's program on this machine. abgen's panel writes this
# file and starts it.
kind=$1 name=$2 all="$HOME/.cache/abgen"
export ABGEN_TAB="$all/tabs/$name" ABGEN_SETTINGS="$all/claude.json" ABGEN_OMP="$all/omp.ts" ABGEN_TALK=
# The person's own shell knows where their programs are. Bash and fish read the
# same thing in "$NAME".
mine() { "${SHELL:-/bin/sh}" -lic "$1"; }
has() { mine "command -v $1" >/dev/null 2>&1; }
again() { printf '\n\033[2m%s Press Enter to start %s.\033[0m ' "$1" "${2:-it again}"; read -r _ || exit; clear; }

case $kind in
  shell)
    "${SHELL:-/bin/sh}" -l
    rm -rf "$ABGEN_TAB" ;;
  claude)
    while :; do
      if ! has claude; then
        again "Claude Code isn't installed on $(hostname). See https://code.claude.com/docs/en/setup." it
        continue
      fi
      rm -f "$ABGEN_TAB/state" # of one that was killed
      ABGEN_TALK=$(cat "$ABGEN_TAB/talk" 2>/dev/null)
      if [ -n "$ABGEN_TALK" ] && ls "$HOME"/.claude/projects/*/"$ABGEN_TALK.jsonl" >/dev/null 2>&1; then
        mine 'exec claude --settings "$ABGEN_SETTINGS" --resume "$ABGEN_TALK"'
      else
        mine 'exec claude --settings "$ABGEN_SETTINGS"'
      fi
      rm -f "$ABGEN_TAB/state"
      again "Claude has ended."
    done ;;
  omp)
    ABGEN_TALK="$HOME/.omp/agent/tabs/$name"
    while :; do
      if ! has omp; then
        again "omp isn't installed on $(hostname)." it
        continue
      fi
      rm -f "$ABGEN_TAB/state"
      if ls "$ABGEN_TALK"/*.jsonl "$ABGEN_TALK"/*/*.jsonl 2>/dev/null | grep -q .; then
        mine 'exec omp --extension "$ABGEN_OMP" --session-dir "$ABGEN_TALK" --continue'
      else
        mine 'exec omp --extension "$ABGEN_OMP" --session-dir "$ABGEN_TALK"'
      fi
      rm -f "$ABGEN_TAB/state"
      again "omp has ended."
    done ;;
esac
