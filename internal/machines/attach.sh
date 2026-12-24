# Runs on the machine when a tab is shown. Set before it: kind, name (the tab's
# folder and its session in tmux), folder, more (places for programs), and the
# texts of run, conf, hooks and omp. It ends with 42 if the tab's program has ended, and
# with 43 if tmux doesn't work.
PATH="$PATH:$more"
all="$HOME/.cache/abgen"
put() { printf '%s\n' "$2" >"$all/$1.$$" && mv "$all/$1.$$" "$all/$1"; }
( # what is made in the tab later gets the machine's usual rights
  umask 077
  mkdir -p "$all/tabs/$name" && put run.sh "$run" && put tmux.conf "$conf" && put claude.json "$hooks" && put omp.ts "$omp"
) || exit 1
cd "$HOME/$folder" 2>/dev/null || cd || exit 1

if ! command -v tmux >/dev/null; then
  printf '\033]7490;plain\007\033[2mThere is no tmux on this machine. Until it is installed, what runs here ends when you close the page.\033[0m\r\n'
  sh "$all/run.sh" "$kind" "$name"
  exit 42
fi
t() { tmux -u -L abgen "$@"; }
if ! t has-session 2>/dev/null; then
  # An older tmux doesn't know every setting. It must not show that in the tab.
  t -f /dev/null new-session -d -s abgen-start 'sleep 5'
  t source-file "$all/tmux.conf" >/dev/null 2>&1
  t set-option -g mouse on
  t set-option -g status off
  infocmp tmux-256color >/dev/null 2>&1 || t set-option -g default-terminal screen-256color
fi
t new-session -A -D -s "$name" "sh '$all/run.sh' $kind $name" || exit 43
t has-session -t "=$name" 2>/dev/null || exit 42
