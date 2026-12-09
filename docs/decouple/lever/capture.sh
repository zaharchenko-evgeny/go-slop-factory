#!/usr/bin/env bash
# capture.sh <worktree> <outdir>
# Builds the factory CLI from <worktree> and records, for both factory definitions:
# doctor, local deploy --plan, describe for every node, Air deploy requests against a fake
# Air API (tracker tokens unset and egress proxied to a dead port, so nothing external is written),
# and a live read-only `tick --all --dry-run`.
set -u
WT=$1; OUT=$2; mkdir -p "$OUT"
LEVER=$(cd "$(dirname "$0")" && pwd)
BIN="$OUT/factory"
(cd "$WT" && go build -o "$BIN" ./cmd/factory) || { echo "build failed"; exit 1; }
(cd "$LEVER/airrec" && go build -o "$OUT/airrec" main.go) || exit 1
FACTORIES=("/Users/Evgenii.Zakharchenko/IdeaProjects/eval/offline-eval-factory" "$WT/factory")
NAMES=(offline-eval slop)
for i in 0 1; do
  F=${FACTORIES[$i]}; n=${NAMES[$i]}
  "$BIN" -C "$F" doctor > "$OUT/$n.doctor.txt" 2>&1; echo "$n doctor exit $?"
  for s in $(awk '/^surfaces:/{f=1;next} f&&/^[^ #]/{f=0} f&&/^  [a-zA-Z0-9_-]+:/{sub(/:.*/,"");gsub(/ /,"");print}' "$F/factory.yaml"); do
    if grep -A1 "^  $s:" "$F/factory.yaml" | grep -q "type: air"; then
      port=$((18000 + i)); "$OUT/airrec" 127.0.0.1:$port "$OUT/$n.air-requests.$s.jsonl" & pid=$!; for _ in $(seq 50); do nc -z 127.0.0.1 $port 2>/dev/null && break; sleep 0.1; done
      env -u GH_TOKEN -u YOUTRACK_TOKEN HTTPS_PROXY=http://127.0.0.1:9 HTTP_PROXY=http://127.0.0.1:9 \
        AIR_API_URL=http://127.0.0.1:$port AIR_API_TOKEN=tok "$BIN" -C "$F" --surface "$s" deploy > "$OUT/$n.air-deploy.$s.txt" 2>&1
      echo "$n air deploy $s exit $? (tracker step expected to fail offline)"; kill $pid; wait $pid 2>/dev/null
    else
      "$BIN" -C "$F" --surface "$s" --json deploy --plan > "$OUT/$n.plan.$s.json" 2>&1; echo "$n plan $s exit $?"
    fi
  done
  for nd in $(awk '/^nodes:/{f=1;next} f&&/^[^ #]/{f=0} f&&/^  [a-zA-Z0-9_-]+:/{sub(/:.*/,"");gsub(/ /,"");print}' "$F/workflow.yaml"); do
    "$BIN" -C "$F" --json describe --node "$nd" > "$OUT/$n.describe.$nd.json" 2>&1 || echo "$n describe $nd exit $?"
  done
  GH_TOKEN=$(gh auth token) timeout 300 "$BIN" -C "$F" --surface local-sbx --json tick --all --dry-run > "$OUT/$n.tick-dry.json" 2> "$OUT/$n.tick-dry.err"
  echo "$n tick --all --dry-run exit $? bytes $(wc -c < "$OUT/$n.tick-dry.json")"
done
