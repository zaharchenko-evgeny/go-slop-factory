#!/usr/bin/env bash
# End-to-end smoke of the kubernetes surface against a local kind cluster.
#
# Needs: go, docker, kind, kubectl and a running kind cluster named "gsf" (context kind-gsf).
# It touches only that context, in the namespace gsf-smoke, which it creates and deletes.
#
#   scripts/k8s-smoke.sh
#
# Steps: build and load the orchestrator image, deploy a one-node factory (sqlite tracker, pod
# executor, a scripted command-harness node), start it, run a task to its final stage, kill the
# orchestrator pod during a second task and check the recovery, then stop, status and
# `undeploy --purge` and check nothing of the factory remains. Exit code is non-zero on any
# failed check.
set -uo pipefail

CLUSTER=gsf
CTX=kind-$CLUSTER
NS=gsf-smoke
FACTORY_NAME=smoke
IMAGE=${SMOKE_IMAGE:-factory:dev}
AGENT_IMAGE=${SMOKE_AGENT_IMAGE:-$IMAGE} # any image with sh, tar and git; pre-load it into kind when it is not $IMAGE
POD=factory-$FACTORY_NAME-0
SELECTOR=app.kubernetes.io/part-of=$FACTORY_NAME

root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
export FACTORY_STATE="$work/state" # keep the throwaway factory out of the shared registry
pass=0
fail=0
failures=()
created_ns=0

# k runs kubectl against the smoke cluster only.
k() { kubectl --context "$CTX" "$@"; }
kn() { k -n "$NS" "$@"; }
fac() { "$work/factory" -C "$work/def" "$@"; }
# inpod runs a factory command next to the journal, in the orchestrator pod.
inpod() { kn exec "$POD" -c factory -- factory -C /etc/factory/definition --surface cluster "$@"; }

log() { printf '\n== %s\n' "$*"; }
ok() { pass=$((pass + 1)); printf '  PASS  %s\n' "$*"; }
bad() { fail=$((fail + 1)); failures+=("$*"); printf '  FAIL  %s\n' "$*"; }
check() { # check <description> <command...>
	local what=$1
	shift
	if "$@" >/dev/null 2>&1; then ok "$what"; else bad "$what"; fi
}
die() { bad "$*"; exit 1; }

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
	if ((fail > 0 || rc != 0)) && ((created_ns == 1)); then
		echo "---- diagnostics ----" >&2
		kn get pods,statefulset,pvc -o wide >&2 2>&1 || true
		kn logs "$POD" -c factory --tail=60 >&2 2>&1 || true
		kn describe pod "$POD" >&2 2>&1 | tail -30 || true
	fi
	if ((created_ns == 1)); then k delete namespace "$NS" --wait=true --timeout=180s >/dev/null 2>&1 || true; fi
	rm -rf "$work"
}
trap cleanup EXIT

task_json() { inpod --json task show "$1"; }
task_done() { task_json "$1" 2>/dev/null | grep -q '"stage": "done"'; }
agent_pods() { kn get pods -l factory.name=$FACTORY_NAME -o name 2>/dev/null; }
agent_pod_exists() { [[ -n "$(agent_pods)" ]]; }
no_agent_pods() { [[ -z "$(agent_pods)" ]]; }
orchestrator_ready() { [[ "$(kn get pod "$POD" -o jsonpath='{.status.containerStatuses[0].ready}' 2>/dev/null)" == true ]]; }
pod_uid() { kn get pod "$POD" -o jsonpath='{.metadata.uid}' 2>/dev/null; }
submit() { # submit <title> -> prints the task id
	inpod --json task submit --title "$1" --stage work | sed -n 's/.*"id": "\(T-[0-9]*\)".*/\1/p' | head -1
}

log "prerequisites"
for bin in go docker kind kubectl; do command -v "$bin" >/dev/null || die "$bin is required"; done
kind get clusters 2>/dev/null | grep -qx "$CLUSTER" || die "no kind cluster named $CLUSTER (kind create cluster --name $CLUSTER)"
k get nodes >/dev/null 2>&1 || die "kind cluster $CLUSTER is not reachable through context $CTX"
if k get namespace "$NS" >/dev/null 2>&1; then die "namespace $NS exists already; delete it before the smoke run"; fi
ok "kind cluster $CLUSTER, context $CTX"

log "build and load images"
(cd "$root" && go build -o "$work/factory" ./cmd/factory) || die "go build failed"
docker build -q -t "$IMAGE" "$root" >/dev/null || die "docker build failed"
kind load docker-image "$IMAGE" --name "$CLUSTER" >/dev/null 2>&1 || die "kind load $IMAGE failed"
if [[ "$AGENT_IMAGE" != "$IMAGE" ]]; then
	docker image inspect "$AGENT_IMAGE" >/dev/null 2>&1 || docker pull -q "$AGENT_IMAGE" >/dev/null || die "cannot pull $AGENT_IMAGE"
	kind load docker-image "$AGENT_IMAGE" --name "$CLUSTER" >/dev/null 2>&1 || die "kind load $AGENT_IMAGE failed"
fi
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
        - 'sleep 20; printf "{\"outcome\":\"done\",\"summary\":\"scripted\"}" > "\$FACTORY_OUT/outcome.json"'

environments:
  main:
    tracker: main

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
  final: [done]
  working:
    work:
      node: do
      timeout: 30m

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
EOF
check "factory validate" fac validate
created_ns=1

log "deploy"
plan=$(fac deploy --plan 2>&1) && ok "deploy --plan" || bad "deploy --plan: $plan"
grep -q 'create StatefulSet' <<<"$plan" && ok "plan shows the StatefulSet as new" || bad "plan lacks 'create StatefulSet'"
fac deploy >"$work/deploy.out" 2>&1 && ok "deploy" || { bad "deploy: $(cat "$work/deploy.out")"; exit 1; }
[[ "$(kn get statefulset "factory-$FACTORY_NAME" -o jsonpath='{.spec.replicas}')" == 0 ]] && ok "deployed stopped (replicas 0)" || bad "replicas is not 0 after deploy"
replan=$(fac deploy --plan 2>&1)
grep -Eq '^ +(create|update)' <<<"$replan" && bad "a second plan still shows changes: $replan" || ok "a second plan is all noop"
[[ -n "$(kn get statefulset,serviceaccount,role,rolebinding,configmap -l "$SELECTOR,app.kubernetes.io/managed-by=go-slop-factory" -o name)" ]] && ok "objects carry the part-of and managed-by labels" || bad "labelled objects missing"

log "start"
if fac start --foreground >"$work/fg.out" 2>&1; then bad "start --foreground on the laptop must fail"; else
	grep -q "only inside its own pod" "$work/fg.out" && ok "start --foreground is refused on the laptop" || bad "start --foreground failed for another reason: $(cat "$work/fg.out")"
fi
fac start >"$work/start.out" 2>&1 && ok "start" || { bad "start: $(cat "$work/start.out")"; exit 1; }
wait_for 120 orchestrator_ready && ok "orchestrator pod $POD is ready" || die "orchestrator pod not ready"
fac --json status | grep -q '"running": true' && ok "status reports running" || bad "status does not report running"
fac status | grep -q 'current' && ok "status: deployed definition is current" || bad "status does not show the definition as current"
wait_for 60 inpod --json task list && ok "factory CLI works in the pod (journal and tracker on the PVC)" || bad "factory CLI in the pod failed"

log "a changed definition rolls the pod"
uid0=$(pod_uid)
printf 'One more line.\n' >>"$work/def/roles/worker.md"
fac status | grep -q 'stale' && ok "status flags the undeployed local edit" || bad "status does not flag the local edit"
fac deploy --plan 2>&1 | grep -q 'update ConfigMap' && ok "plan shows the ConfigMap update" || bad "plan does not show the ConfigMap update"
fac deploy >"$work/redeploy.out" 2>&1 && ok "redeploy" || bad "redeploy: $(cat "$work/redeploy.out")"
wait_for 120 bash -c "[[ \"\$(kubectl --context $CTX -n $NS get pod $POD -o jsonpath='{.metadata.uid}' 2>/dev/null)\" != '$uid0' ]]" && ok "the pod was replaced" || bad "the pod was not rolled"
wait_for 120 orchestrator_ready && ok "rolled pod is ready" || bad "rolled pod is not ready"
[[ "$(kn get statefulset "factory-$FACTORY_NAME" -o jsonpath='{.spec.replicas}')" == 1 ]] && ok "redeploy kept replicas at 1" || bad "redeploy changed replicas"
wait_for 60 bash -c "'$work/factory' -C '$work/def' status | grep -q 'current'" && ok "status: definition is current again" || bad "status still stale"

log "task 1: runs to its final stage in an agent pod"
t1=$(submit "smoke 1")
[[ -n "$t1" ]] && ok "submitted $t1 through kubectl exec" || die "task submit failed"
wait_for 90 agent_pod_exists && ok "an agent pod was created" || bad "no agent pod appeared"
wait_for 180 task_done "$t1" && ok "$t1 reached the final stage" || bad "$t1 did not reach done"
wait_for 60 no_agent_pods && ok "the agent pod is gone" || bad "an agent pod is left: $(agent_pods)"

log "task 2: the orchestrator pod is deleted mid-run"
t2=$(submit "smoke 2")
[[ -n "$t2" ]] && ok "submitted $t2" || die "task submit failed"
wait_for 90 agent_pod_exists && ok "an agent pod is running" || bad "no agent pod appeared"
uid_before=$(pod_uid)
kn delete pod "$POD" --wait=false >/dev/null 2>&1 && ok "deleted $POD mid-run" || bad "could not delete $POD"
wait_for 120 bash -c "[[ \"\$(kubectl --context $CTX -n $NS get pod $POD -o jsonpath='{.metadata.uid}' 2>/dev/null)\" != '$uid_before' ]]" && ok "StatefulSet recreated the pod" || bad "no new orchestrator pod"
wait_for 120 orchestrator_ready && ok "new orchestrator pod is ready" || bad "new orchestrator pod is not ready"
wait_for 240 task_done "$t2" && ok "$t2 recovered and reached the final stage" || bad "$t2 did not recover"
wait_for 60 no_agent_pods && ok "no agent pod is left after recovery" || bad "an agent pod is left: $(agent_pods)"
task_json "$t1" | grep -q '"stage": "done"' && ok "$t1 is still done after the restart (journal and tracker survived on the PVC)" || bad "$t1 lost its state"

log "stop, status"
fac stop >"$work/stop.out" 2>&1 && ok "stop" || bad "stop: $(cat "$work/stop.out")"
wait_for 60 bash -c "! kubectl --context $CTX -n $NS get pod $POD >/dev/null 2>&1" && ok "orchestrator pod is gone" || bad "orchestrator pod still exists"
fac --json status | grep -q '"running": false' && ok "status reports stopped" || bad "status does not report stopped"
fac --json status | grep -q '"deployed": true' && ok "status reports deployed" || bad "status does not report deployed"
[[ -n "$(kn get pvc -l "$SELECTOR" -o name)" ]] && ok "the state PVC survives a stop" || bad "the state PVC is gone after stop"

log "undeploy --purge"
fac undeploy --purge >"$work/undeploy.out" 2>&1 && ok "undeploy --purge" || bad "undeploy: $(cat "$work/undeploy.out")"
left=$(k get statefulset,pods,pvc,configmap,serviceaccount,role,rolebinding,service,ingress -A -l "$SELECTOR" -o name 2>&1)
[[ -z "$left" ]] && ok "nothing labelled $SELECTOR remains" || bad "left behind: $left"
no_agent_pods && ok "no agent pod remains" || bad "agent pods remain"
fac --json status | grep -q '"deployed": false' && ok "status reports not deployed" || bad "status still reports deployed"

log "summary"
printf '  %d passed, %d failed\n' "$pass" "$fail"
if ((fail > 0)); then
	printf '  failed: %s\n' "${failures[@]}"
	exit 1
fi
echo "  k8s smoke OK (context $CTX, namespace $NS removed)"
