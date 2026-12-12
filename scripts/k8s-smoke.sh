#!/usr/bin/env bash
# End-to-end smoke of the kubernetes surface against a local kind cluster.
#
# Needs: go, docker, kind, kubectl, python3 and a running kind cluster named "gsf" (context kind-gsf).
# It touches only that context, in the namespace gsf-smoke, which it creates and deletes.
#
#   scripts/k8s-smoke.sh
#
# Steps: build and load the orchestrator image, deploy a factory (sqlite tracker, pod executor,
# scripted command-harness nodes), start it, then drive it from this machine only through
# `factory --surface cluster ...`: every command of the factory-orchestrator skill's sections 2 to 5
# (describe, status, overview, task submit/attach/stage/list/show/reply/followup/exec, halt, resume,
# tick, run --dry-run, logs, ui) runs against the in-pod state, and each --json result must parse.
# It also checks a rolling redeploy, the recovery after the orchestrator pod is deleted mid-run,
# stop, and `undeploy --purge` leaving nothing of the factory behind. Exit code is non-zero on any
# failed check. SMOKE_KEEP=1 keeps the namespace for inspection.
set -uo pipefail

CLUSTER=gsf
CTX=kind-$CLUSTER
NS=${SMOKE_NS:-gsf-smoke}
FACTORY_NAME=smoke
IMAGE=${SMOKE_IMAGE:-factory:dev}
AGENT_IMAGE=factory-smoke-agent:dev # $IMAGE plus a git repo at /srv/repo, so the smoke needs no network
POD=factory-$FACTORY_NAME-0
SELECTOR=app.kubernetes.io/part-of=$FACTORY_NAME

root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
# The laptop side keeps its registry and state in the work dir, away from the operator's own factories.
export FACTORY_STATE="$work/state"
pass=0
fail=0
failures=()
created_ns=0
ui_pid=""

# k runs kubectl against the smoke cluster only.
k() { kubectl --context "$CTX" "$@"; }
kn() { k -n "$NS" "$@"; }
# fac runs a factory command on this machine from the local definition; rem and rj go through the
# cluster surface, which forwards state commands into the orchestrator pod.
fac() { "$work/factory" -C "$work/def" "$@"; }
rem() { fac --surface cluster "$@"; }
rj() { rem --json "$@"; }

log() { printf '\n== %s\n' "$*"; }
ok() { pass=$((pass + 1)); printf '  PASS  %s\n' "$*"; }
bad() { fail=$((fail + 1)); failures+=("$*"); printf '  FAIL  %s\n' "$*"; }
check() { # check <description> <command...>
	local what=$1
	shift
	if "$@" >/dev/null 2>&1; then ok "$what"; else bad "$what"; fi
}
die() { bad "$*"; exit 1; }

# out_has <extended-regex> <command...>: the command's combined output matches. The output is captured
# first: `cmd | grep -q` under pipefail fails when grep exits before cmd has written everything.
out_has() {
	local pat=$1 out
	shift
	out=$("$@" 2>&1)
	grep -Eq -- "$pat" <<<"$out"
}
# jx <python-expr over d> <command...>: print the expression over the command's JSON stdout. Fails when
# the command exits non-zero or its stdout is not JSON.
jx() {
	local expr=$1 out
	shift
	out=$("$@" 2>"$work/jx.err") || { cat "$work/jx.err" >&2; return 1; }
	python3 -c 'import json,sys; d=json.loads(sys.argv[1]); print(eval(sys.argv[2]))' "$out" "$expr"
}
# jcheck <description> <python-bool-expr over d> <command...>: the command exits 0, prints JSON, and the expression holds.
jcheck() {
	local what=$1 expr=$2 v
	shift 2
	v=$(jx "$expr" "$@" 2>&1) && [[ $v == True ]] && ok "$what" || bad "$what (got: ${v:0:300})"
}

# wait_for <seconds> <command...>: run the command every 2s until it succeeds.
wait_for() {
	local deadline=$((SECONDS + $1))
	shift
	while ((SECONDS < deadline)); do
		if "$@" >/dev/null 2>&1; then return 0; fi
		sleep 2
	done
	return 1
}

cleanup() {
	local rc=$?
	if [[ -n "$ui_pid" ]]; then kill "$ui_pid" 2>/dev/null; fi
	if ((fail > 0 || rc != 0)) && ((created_ns == 1)); then
		echo "---- diagnostics ----" >&2
		kn get pods,statefulset,pvc -o wide >&2 2>&1 || true
		kn logs "$POD" -c factory --tail=60 >&2 2>&1 || true
		kn describe pod "$POD" >&2 2>&1 | tail -30 || true
	fi
	if ((created_ns == 1)) && [[ -z "${SMOKE_KEEP:-}" ]]; then k delete namespace "$NS" --wait=true --timeout=180s >/dev/null 2>&1 || true; fi
	rm -rf "$work"
}
trap cleanup EXIT

task_stage() { jx 'd["task"]["stage"]' rj task show "$1" 2>/dev/null; }
task_in() { [[ "$(task_stage "$1")" == "$2" ]]; }
task_done() { task_in "$1" done; }
needs_reply() { [[ "$(jx 'any(t["id"] == "'"$1"'" and t.get("needs_reply") for g in d["stages"] for t in g["tasks"])' rj task list)" == True ]]; }
# Agent pods carry factory.run (the orchestrator pod does not) and the factory in part-of; factory.name is the executor name.
agent_pods() { kn get pods -l "$SELECTOR,factory.run" -o name 2>/dev/null; }
agent_pod_exists() { [[ -n "$(agent_pods)" ]]; }
no_agent_pods() { [[ -z "$(agent_pods)" ]]; }
orchestrator_ready() { [[ "$(kn get pod "$POD" -o jsonpath='{.status.containerStatuses[?(@.name=="factory")].ready}' 2>/dev/null)" == true ]]; }
pod_uid() { kn get pod "$POD" -o jsonpath='{.metadata.uid}' 2>/dev/null; }
pod_replaced() { [[ "$(pod_uid)" != "$1" ]]; }
submit() { # submit <title> <stage> [extra task submit args...] -> prints the task id
	local title=$1 stage=$2
	shift 2
	jx 'd["created"][0]["id"]' rj task submit --title "$title" --stage "$stage" "$@"
}

log "prerequisites"
for bin in go docker kind kubectl python3; do command -v "$bin" >/dev/null || die "$bin is required"; done
kind get clusters 2>/dev/null | grep -qx "$CLUSTER" || die "no kind cluster named $CLUSTER (kind create cluster --name $CLUSTER)"
k get nodes >/dev/null 2>&1 || die "kind cluster $CLUSTER is not reachable through context $CTX"
if k get namespace "$NS" >/dev/null 2>&1; then die "namespace $NS exists already; delete it before the smoke run"; fi
ok "kind cluster $CLUSTER, context $CTX"

log "build and load images"
(cd "$root" && go build -o "$work/factory" ./cmd/factory) || die "go build failed"
docker build -q -t "$IMAGE" "$root" >/dev/null || die "docker build failed"
docker build -q -t "$AGENT_IMAGE" - >/dev/null <<EOF || die "docker build of the agent image failed"
FROM $IMAGE
USER root
RUN git init -q -b main /srv/repo && cd /srv/repo && echo smoke > README \
 && git add README && git -c user.name=smoke -c user.email=smoke@localhost commit -q -m init && chown -R 10001 /srv/repo
USER 10001
EOF
for img in "$IMAGE" "$AGENT_IMAGE"; do
	kind load docker-image "$img" --name "$CLUSTER" >/dev/null 2>&1 || die "kind load $img failed"
done
ok "images $IMAGE and $AGENT_IMAGE loaded into $CLUSTER"

log "write the factory definition"
mkdir -p "$work/def/roles"
cat >"$work/def/factory.yaml" <<EOF
name: $FACTORY_NAME
surface: cluster

trackers:
  main:
    adapter: sqlite

roles:
  worker:
    prompt: roles/worker.md

agents:
  worker:
    role: worker
    harness: command
    settings:
      binary: /bin/sh
      args:
        - -c
        - 'echo working; sleep 20; printf "{\"outcome\":\"done\",\"summary\":\"scripted\"}" > "\$FACTORY_OUT/outcome.json"'
  quick:
    role: worker
    harness: command
    settings:
      binary: /bin/sh
      args:
        - -c
        - 'echo quick; printf "{\"outcome\":\"done\",\"summary\":\"scripted\"}" > "\$FACTORY_OUT/outcome.json"'
  asker:
    role: worker
    harness: command
    settings:
      binary: /bin/sh
      args:
        - -c
        - 'echo asking; printf "{\"outcome\":\"ask\"}" > "\$FACTORY_OUT/outcome.json"'

environments:
  main:
    tracker: main
    repos:
      - {name: repo, url: file:///srv/repo, branch: main}

executors:
  agents:
    type: pod
    namespace: $NS
    image: $AGENT_IMAGE

surfaces:
  cluster:
    type: kubernetes
    context: $CTX
    namespace: $NS
    image: $IMAGE
    executor: agents
    poll_interval: 5s
    grace_period: 30s
    storage:
      size: 1Gi
EOF
printf '# Worker\nA scripted step.\n' >"$work/def/roles/worker.md"
cat >"$work/def/workflow.yaml" <<'EOF'
stages:
  final: [done, parked]
  waiting:
    needs-answers:
      wait: task.last_human_comment_after_bot
  working:
    work:
      node: do
      timeout: 30m
    asking:
      node: ask
      timeout: 30m
    finish:
      node: finish
      timeout: 30m

rules:
  - on: [comment.by_person]
    when: 'task.stage == "needs-answers" && task.last_human_comment_after_bot'
    do:
      - stage.set: finish

nodes:
  do:
    agent: worker
    environment: main
    on: [stage.changed]
    when: 'task.stage == "work"'
    outcomes:
      done:
        do:
          - stage.set: done
  ask:
    agent: asker
    environment: main
    on: [stage.changed]
    when: 'task.stage == "asking"'
    outcomes:
      ask:
        do:
          - comment.put:
              body: "Which colour?"
          - stage.set: needs-answers
  finish:
    agent: quick
    environment: main
    on: [stage.changed]
    when: 'task.stage == "finish"'
    outcomes:
      done:
        do:
          - stage.set: done
EOF
jcheck "factory validate --json" 'd.get("ok", True) is not False' fac --json validate
created_ns=1

log "deploy"
plan=$(fac deploy --plan 2>&1) && ok "deploy --plan" || bad "deploy --plan: $plan"
grep -q 'create StatefulSet' <<<"$plan" && ok "plan shows the StatefulSet as new" || bad "plan lacks 'create StatefulSet': $plan"
jcheck "deploy --plan --json parses" 'len(d["items"]) > 0' fac --json deploy --plan
fac deploy >"$work/deploy.out" 2>&1 && ok "deploy" || { bad "deploy: $(cat "$work/deploy.out")"; exit 1; }
[[ "$(kn get statefulset "factory-$FACTORY_NAME" -o jsonpath='{.spec.replicas}')" == 0 ]] && ok "deployed stopped (replicas 0)" || bad "replicas is not 0 after deploy"
replan=$(fac deploy --plan 2>&1)
grep -Eq '^ +(create|update)' <<<"$replan" && bad "a second plan still shows changes: $replan" || ok "a second plan is all noop"
[[ -n "$(kn get statefulset,serviceaccount,role,rolebinding,configmap -l "$SELECTOR,app.kubernetes.io/managed-by=go-slop-factory" -o name)" ]] && ok "objects carry the part-of and managed-by labels" || bad "labelled objects missing"
ui_ctrs=$(kn get statefulset "factory-$FACTORY_NAME" -o jsonpath='{range .spec.template.spec.containers[*]}{.name}={.volumeMounts[?(@.name=="state")].readOnly} {end}')
[[ "$ui_ctrs" == *"ui=true"* ]] && ok "the pod has a ui container with the state volume read-only ($ui_ctrs)" || bad "no read-only ui container: $ui_ctrs"

log "start"
if fac start --foreground >"$work/fg.out" 2>&1; then bad "start --foreground on the laptop must fail"; else
	grep -q "only inside its own pod" "$work/fg.out" && ok "start --foreground is refused on the laptop" || bad "start --foreground failed for another reason: $(cat "$work/fg.out")"
fi
if rem task list >"$work/stopped.out" 2>&1; then bad "a forwarded command must fail while the factory is stopped"; else
	grep -q 'factory --surface cluster start' "$work/stopped.out" && ok "a forwarded command on a stopped factory says to start it" || bad "unclear error for a stopped factory: $(cat "$work/stopped.out")"
fi
fac start >"$work/start.out" 2>&1 && ok "start" || { bad "start: $(cat "$work/start.out")"; exit 1; }
wait_for 120 orchestrator_ready && ok "orchestrator pod $POD is ready" || die "orchestrator pod not ready"
st=$(fac --json status 2>&1)
grep -q '"running": true' <<<"$st" && ok "status reports running" || bad "status does not report running: $st"
out_has 'current' fac status && ok "status: deployed definition is current" || bad "status does not show the definition as current"
wait_for 60 rj task list && ok "forwarded task list works (journal and tracker on the PVC)" || bad "forwarded task list failed"

log "skill section 2: describe, status, validate, doctor, overview"
jcheck "describe --json: capabilities.remote and the in-pod capabilities" \
	'all(d["capabilities"][c] is True for c in ("remote", "executor", "journal", "halt", "followup", "exec")) and d["surface_type"] == "kubernetes"' rem --json describe
jcheck "describe --json: the sqlite tracker can create tasks and take CLI replies" \
	'd["trackers"][0]["can_create"] is True and d["trackers"][0]["can_cli_reply"] is True' rem --json describe
jcheck "describe --node --json" 'd is not None' rem --json describe --node do
jcheck "status --json: running with an integer active_runs" 'd["running"] is True and d["deployed"] is True and isinstance(d["active_runs"], int)' rem --json status
jcheck "doctor --json parses" 'd is not None' fac --json doctor
jcheck "overview --json: the factory row carries status and tasks from the pod" \
	'[f for f in d["factories"] if f["name"] == "smoke"][0]["status"]["running"] is True and [f for f in d["factories"] if f["name"] == "smoke"][0]["tasks"]["total"] >= 0 and not [f for f in d["factories"] if f["name"] == "smoke"][0].get("error")' fac --json overview

log "a changed definition rolls the pod"
uid0=$(pod_uid)
printf 'One more line.\n' >>"$work/def/roles/worker.md"
out_has 'stale' fac status && ok "status flags the undeployed local edit" || bad "status does not flag the local edit"
plan=$(fac deploy --plan 2>&1)
grep -q 'update ConfigMap' <<<"$plan" && ok "plan shows the ConfigMap update" || bad "plan does not show the ConfigMap update: $plan"
fac deploy >"$work/redeploy.out" 2>&1 && ok "redeploy" || bad "redeploy: $(cat "$work/redeploy.out")"
wait_for 120 pod_replaced "$uid0" && ok "the pod was replaced" || bad "the pod was not rolled"
wait_for 120 orchestrator_ready && ok "rolled pod is ready" || bad "rolled pod is not ready"
[[ "$(kn get statefulset "factory-$FACTORY_NAME" -o jsonpath='{.spec.replicas}')" == 1 ]] && ok "redeploy kept replicas at 1" || bad "redeploy changed replicas"
wait_for 60 out_has 'current' fac status && ok "status: definition is current again" || bad "status still stale"

log "skill sections 3 and 4: submit, attach, stage, list, show"
t1=$(submit "smoke 1" work --body "first body" --labels a,b)
[[ -n "$t1" ]] && ok "task submit --json created $t1" || die "task submit failed"
wait_for 90 agent_pod_exists && ok "an agent pod was created" || bad "no agent pod appeared"
jcheck "task list --json shows $t1 while it works" 'any(t["id"] == "'"$t1"'" for g in d["stages"] for t in g["tasks"])' rj task list
jcheck "task list --stage filters" 'all(g["stage"] == "work" for g in d["stages"] if g["tasks"])' rj task list --stage work
jcheck "task show --json: body, labels and history" 'd["task"]["id"] == "'"$t1"'" and d["body"] == "first body" and "a" in d["labels"] and len(d["history"]) > 0' rj task show "$t1"
wait_for 180 task_done "$t1" && ok "$t1 reached the final stage" || bad "$t1 did not reach done"
wait_for 60 no_agent_pods && ok "the agent pod is gone" || bad "an agent pod is left: $(agent_pods)"
jcheck "task show --json lists the run from the in-pod journal" 'len(d["runs"]) >= 1 and d["runs"][0]["state"] == "succeeded"' rj task show "$t1"

printf 'multi\nline body\n' >"$work/body.md"
t2=$(submit "smoke body file" parked --body "@$work/body.md")
[[ -n "$t2" ]] && ok "task submit --body @file created $t2" || bad "task submit --body @file failed"
jcheck "the @file body reached the pod unchanged" 'd["body"] == "multi\nline body\n" or d["body"] == "multi\nline body"' rj task show "$t2"
printf '[{"title":"batch a","stage":"parked"},{"title":"batch b","stage":"parked"}]' >"$work/batch.json"
jcheck "task submit --batch file created two tasks" 'len(d["created"]) == 2' rj task submit --batch "$work/batch.json"
jcheck "task attach --json" 'd is not None' rj task attach "$t2" --stage parked
jcheck "task stage moves $t2 to work" 'd is not None' rj task stage "$t2" work
wait_for 180 task_done "$t2" && ok "$t2 ran after the stage change and reached done" || bad "$t2 did not reach done"

log "needs_reply answered with task reply"
t3=$(submit "smoke ask" asking)
[[ -n "$t3" ]] && ok "submitted $t3 to the asking stage" || die "task submit failed"
wait_for 120 task_in "$t3" needs-answers && ok "$t3 is waiting in needs-answers" || bad "$t3 never reached needs-answers"
wait_for 30 needs_reply "$t3" && ok "task list reports needs_reply for $t3" || bad "needs_reply is not set for $t3"
jcheck "task show --json carries the agent's question" 'any("Which colour?" in c.get("body", "") for c in d["comments"])' rj task show "$t3"
jcheck "task reply --json" 'd is not None' rj task reply "$t3" "blue"
wait_for 180 task_done "$t3" && ok "$t3 resumed after the reply and reached done" || bad "$t3 did not finish after the reply"
jcheck "the reply is in the task comments" 'any("blue" in c.get("body", "") for c in d["comments"])' rj task show "$t3"

log "skill section 5: followup, exec, halt, resume, tick, run, logs"
t4=$(submit "smoke parked" parked)
jcheck "task followup --json runs an agent turn in a pod" 'd["state"] == "succeeded" and d["exit_code"] == 0' rj task followup "$t4" --prompt "say hi" --agent quick
jcheck "task exec -- git status runs in the task's pod workspace" 'd["exit_code"] == 0 and "branch" in d["stdout"].lower()' rj task exec "$t4" -- git status
wait_for 60 no_agent_pods && ok "followup and exec left no pod behind" || bad "a pod is left: $(agent_pods)"
if rem task open "$t4" >"$work/open.out" 2>&1; then bad "task open must be refused on a surface with remote state"; else
	grep -q 'task followup' "$work/open.out" && ok "task open is refused and points at task followup and exec" || bad "task open failed for another reason: $(cat "$work/open.out")"
fi
jcheck "halt --json" 'd["halted"] is True' rj halt --reason smoke-halt --by smoke
st=$(fac --json status 2>&1)
grep -q 'halted=true' <<<"$st" && grep -q 'reason=smoke-halt' <<<"$st" && ok "status detail shows the halt and its reason" || bad "status does not show the halt: $st"
jcheck "resume --json" 'd["halted"] is False' rj resume
st=$(fac --json status 2>&1)
grep -q 'halted=true' <<<"$st" && bad "status still shows the halt after resume: $st" || ok "status no longer shows the halt"
jcheck "tick --all --dry-run --json" 'd is None or isinstance(d, (list, dict))' rj tick --all --dry-run
jcheck "run <ref> --dry-run --json" 'd is not None' rj run "$t4" --dry-run
run_id=$(jx 'd["runs"][0]["run_id"]' rj task show "$t1")
out_has 'working' rem logs --run "$run_id" && ok "logs --run $run_id prints the agent output" || bad "logs --run $run_id printed no agent output"
[[ -n "$(rem logs --daemon 2>&1)" ]] && ok "logs --daemon prints the orchestrator log" || bad "logs --daemon printed nothing"

log "ui: port-forward to the read-only container"
port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
"$work/factory" -C "$work/def" --surface cluster ui --addr "127.0.0.1:$port" >"$work/ui.out" 2>&1 &
ui_pid=$!
ui_tasks() { curl -fsS "http://127.0.0.1:$port/api/tasks"; }
wait_for 60 ui_tasks && ok "the forwarded UI answers HTTP on 127.0.0.1:$port" || bad "the UI did not answer: $(cat "$work/ui.out")"
ui_task() { curl -fsS "http://127.0.0.1:$port/api/tasks/main/$t1"; }
jcheck "the UI reads the tasks from the read-only state volume" 'd["total"] >= 1' ui_tasks
jcheck "the UI reads the runs from the journal on the read-only volume" 'len(d["runs"]) >= 1' ui_task
grep -q "http://127.0.0.1:$port" "$work/ui.out" && ok "ui printed the local URL" || bad "ui printed no URL: $(cat "$work/ui.out")"
kill "$ui_pid" 2>/dev/null
wait "$ui_pid" 2>/dev/null
ui_pid=""
wait_for 20 bash -c "! curl -fsS http://127.0.0.1:$port/ >/dev/null 2>&1" && ok "stopping ui closes the port-forward" || bad "the port-forward is still open"
# the container restarts the UI in a loop, so a crash shows as repeated start lines, not as a restart count
ui_log=$(kn logs "$POD" -c ui 2>&1)
[[ "$(grep -c 'serving progress UI' <<<"$ui_log")" == 1 ]] && ok "the ui container started once and kept serving" || bad "the ui container restarted: $ui_log"

log "the orchestrator pod is deleted mid-run"
t5=$(submit "smoke 5" work)
[[ -n "$t5" ]] && ok "submitted $t5" || die "task submit failed"
wait_for 90 agent_pod_exists && ok "an agent pod is running" || bad "no agent pod appeared"
uid_before=$(pod_uid)
kn delete pod "$POD" --wait=false >/dev/null 2>&1 && ok "deleted $POD mid-run" || bad "could not delete $POD"
wait_for 120 pod_replaced "$uid_before" && ok "StatefulSet recreated the pod" || bad "no new orchestrator pod"
wait_for 120 orchestrator_ready && ok "new orchestrator pod is ready" || bad "new orchestrator pod is not ready"
wait_for 240 task_done "$t5" && ok "$t5 recovered and reached the final stage" || bad "$t5 did not recover"
wait_for 60 no_agent_pods && ok "no agent pod is left after recovery" || bad "an agent pod is left: $(agent_pods)"
task_done "$t1" && ok "$t1 is still done after the restart (journal and tracker survived on the PVC)" || bad "$t1 lost its state"

log "stop with an agent pod mid-run"
t6=$(submit "smoke 6" work)
[[ -n "$t6" ]] && ok "submitted $t6" || die "task submit failed"
leftover_pods() { agent_pods; }
wait_for 90 bash -c '[[ -n "$(kubectl --context '"$CTX"' -n '"$NS"' get pods -l '"$SELECTOR"',factory.run -o name 2>/dev/null)" ]]' && ok "an agent pod labelled $SELECTOR is running" || bad "no agent pod carries $SELECTOR"
# a graceful stop tears the run's pod down; --now kills the orchestrator first, as a crash does
fac stop --now >"$work/stop.out" 2>&1 && ok "stop --now" || bad "stop --now: $(cat "$work/stop.out")"
[[ -n "$(leftover_pods)" ]] && ok "the agent pod outlives the killed orchestrator (deliberately left behind)" || bad "no agent pod was left behind, so the undeploy check below proves nothing"
wait_for 60 bash -c "! kubectl --context $CTX -n $NS get pod $POD >/dev/null 2>&1" && ok "orchestrator pod is gone" || bad "orchestrator pod still exists"
st=$(fac --json status 2>&1)
grep -q '"running": false' <<<"$st" && ok "status reports stopped" || bad "status does not report stopped: $st"
grep -q '"deployed": true' <<<"$st" && ok "status reports deployed" || bad "status does not report deployed: $st"
[[ -n "$(kn get pvc -l "$SELECTOR" -o name)" ]] && ok "the state PVC survives a stop" || bad "the state PVC is gone after stop"

log "undeploy --purge"
fac undeploy --purge >"$work/undeploy.out" 2>&1 && ok "undeploy --purge" || bad "undeploy: $(cat "$work/undeploy.out")"
left=$(k get statefulset,pods,pvc,configmap,serviceaccount,role,rolebinding,service,ingress -A -l "$SELECTOR" -o name 2>&1)
[[ -z "$left" ]] && ok "nothing labelled $SELECTOR remains" || bad "left behind: $left"
[[ -z "$(leftover_pods)" ]] && ok "undeploy --purge removed the agent pod a stopped run left behind" || bad "agent pods remain: $(leftover_pods)"
[[ -z "$(kn get networkpolicy -l "$SELECTOR" -o name 2>&1)" ]] && ok "no agent NetworkPolicy remains" || bad "agent NetworkPolicies remain"
st=$(fac --json status 2>&1)
grep -q '"deployed": false' <<<"$st" && ok "status reports not deployed" || bad "status still reports deployed: $st"

log "summary"
printf '  %d passed, %d failed\n' "$pass" "$fail"
if ((fail > 0)); then
	printf '  failed: %s\n' "${failures[@]}"
	exit 1
fi
echo "  k8s smoke OK (context $CTX, namespace $NS removed)"
