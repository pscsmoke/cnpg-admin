#!/usr/bin/env bash
# Regenerates the screenshots in docs/images from the demo environment:
# starts hack/demo, makes a few changes with the CLI so the audit log has
# records, serves the web dashboard, lets live metrics collect for a while,
# then takes the web (Playwright) and TUI (tmux) screenshots.
#
#   make screenshots                     # WARMUP=15m by default
#   WARMUP=1m make screenshots           # quicker, shorter metric charts
#
# Needs: Go, Node.js with Playwright (npm i -g playwright && npx playwright
# install chromium), tmux, and on Linux the 10.244.0.0/16 route the demo
# prints for live metrics.
set -euo pipefail
cd "$(dirname "$0")/../.."

warmup=${WARMUP:-15m}
out=docs/images
work=.cache/demo
mkdir -p "$work" "$out/web" "$out/tui"
rm -f "$work/audit.jsonl" "$work"/*.ansi

export KUBECONFIG=$work/kubeconfig
export CNPG_ADMIN_AUDIT_LOG=$work/audit.jsonl
bin=bin/cnpg-admin

pids=()
cleanup() { for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done; }
trap cleanup EXIT

go build -o "$work/demo" ./hack/demo
"$work/demo" --out "$KUBECONFIG" > "$work/demo.out" 2> >(tee "$work/demo.err" >&2) &
pids+=($!)
for _ in $(seq 120); do grep -q ready "$work/demo.err" 2>/dev/null && break; sleep 1; done

# A few changes, so the audit log and Events have something to show.
"$bin" --context prod-eu database create analytics -c orders-db -n orders --owner reporting_ro --yes > /dev/null
"$bin" --context prod-eu cluster config set orders-db log_min_duration_statement=250ms -n orders --yes > /dev/null
"$bin" --context prod-eu backup schedule create ledger --schedule "0 0 23 * * *" -n orders --yes > /dev/null
"$bin" --context prod-eu role create billing_app -c orders-db -n orders --login --yes > /dev/null

"$bin" serve --addr 127.0.0.1:8484 > "$work/serve.out" 2>&1 &
pids+=($!)
sleep 2
link=$(grep -o 'http://[^ ]*' "$work/serve.out")

# Keep the metrics collectors busy while history builds up.
token=${link#*token=}
curl -s -c "$work/cookies" "$link" -o /dev/null
end=$(( $(date +%s) + $(go run ./hack/screenshots/seconds.go "$warmup") ))
echo "collecting metrics for $warmup"
while [ "$(date +%s)" -lt "$end" ]; do
  for c in prod-eu staging; do curl -s -b "$work/cookies" "http://127.0.0.1:8484/api/contexts/$c/metrics" > /dev/null; done
  curl -s -b "$work/cookies" "http://127.0.0.1:8484/api/clusters/prod-eu/orders/orders-db/metrics" > /dev/null
  sleep 15
done
unset token

node hack/screenshots/web.cjs "$link" "$out/web"
BIN=$bin hack/screenshots/tui.sh "$work"
node hack/screenshots/ansi.cjs "$work" "$out/tui"
