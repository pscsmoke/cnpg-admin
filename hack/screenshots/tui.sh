#!/usr/bin/env bash
# Drives `cnpg-admin tui` in tmux against the demo environment and saves each
# screen as <name>.ansi in $1. hack/screenshots/run.sh calls it.
set -euo pipefail
out=${1:?output dir}
bin=${BIN:-bin/cnpg-admin}
session=cnpg-admin-docs
mkdir -p "$out"
tmux kill-session -t "$session" 2>/dev/null || true
tmux new-session -d -s "$session" -x 150 -y 40 "TERM=xterm-256color COLORTERM=truecolor $bin tui --context prod-eu,staging,dr-west --refresh 0"
trap 'tmux kill-session -t "$session" 2>/dev/null || true' EXIT

keys() { tmux send-keys -t "$session" "$@"; }
snap() { sleep "${2:-2}"; tmux capture-pane -t "$session" -e -p > "$out/$1.ansi"; echo "captured $1"; }
home() { keys Escape; sleep 0.4; keys Escape; sleep 0.4; keys Escape; sleep 0.6; }

sleep 5
snap tui-fleet 1
# The first row is the worst cluster; move to prod-eu orders/orders-db.
keys / ; sleep 0.3; tmux send-keys -t "$session" -l "prod-eu orders-db"; keys Enter
keys Enter
snap tui-detail
home
keys / ; sleep 0.3; tmux send-keys -t "$session" -l "prod-eu orders-db"; keys Enter; sleep 1
keys O
snap tui-operate 3
home
keys / ; sleep 0.3; tmux send-keys -t "$session" -l "prod-eu orders-db"; keys Enter; sleep 1
keys M
snap tui-metrics 4
home
keys / ; sleep 0.3; tmux send-keys -t "$session" -l "prod-eu orders-db"; keys Enter; sleep 1
keys B
snap tui-backups 3
home
keys / ; sleep 0.3; tmux send-keys -t "$session" -l "prod-eu orders-db"; keys Enter; sleep 1
keys D
snap tui-databases 3
home
keys A
snap tui-audit 3
home
keys '?'
snap tui-help 1
