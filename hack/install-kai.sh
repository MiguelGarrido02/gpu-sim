#!/usr/bin/env bash
#
# Install KAI Scheduler on the gpu-sim development cluster.
#
# KAI is the primary scheduler under test: it is the one that reads GPU topology and
# does gang scheduling, so it is what the simulated ResourceSlices have to satisfy.
set -euo pipefail

KAI_VERSION="${KAI_VERSION:-v0.17.0}"
KAI_CHART="oci://ghcr.io/kai-scheduler/kai-scheduler/kai-scheduler"
KAI_NAMESPACE="${KAI_NAMESPACE:-kai-scheduler}"

log() { printf '\n\033[1;34m==>\033[0m %s\n' "$*"; }

# retry runs a command every two seconds until it succeeds, for up to three minutes. The
# last attempt runs with its output visible, so a real failure says why.
retry() {
  for _ in $(seq 1 90); do
    if "$@" >/dev/null 2>&1; then
      return 0
    fi
    sleep 2
  done
  "$@"
}

log "Installing KAI Scheduler ${KAI_VERSION}"
helm upgrade --install kai-scheduler "${KAI_CHART}" \
  --version "${KAI_VERSION}" \
  --namespace "${KAI_NAMESPACE}" --create-namespace \
  --wait --timeout 10m

log "Waiting for the default queue hierarchy"
# The operator creates default-parent-queue/default-queue on a fresh install; workloads
# must reference a queue to be schedulable at all.
retry kubectl get queue default-queue

# Both default queues ship with a GPU quota of zero. Preemptible workloads (a Job, by
# default) may exceed their quota, so they schedule anyway; non-preemptible ones (a
# Deployment) may not, and are refused with "Non-preemptible workload is over quota" —
# an error about quota on a cluster where quota was never configured, which is a
# thoroughly confusing thing to hit on a fresh install.
#
# Quota is hierarchical, so raising it on the leaf alone is not enough: the parent caps
# the child, and the error simply moves from one queue to the other.
#
# Both are set to a GPU count comfortably above any simulated cluster. Quota is a
# scheduling policy rather than a property of the hardware, so it stays here rather than
# in the topology; Phase 3 makes it a per-scenario choice.
#
# Retried because the queue objects appear before the webhook that validates them answers:
# Helm only waits for the operator, which then deploys the rest of KAI on its own.
log "Removing the default GPU quota so simulated workloads are not refused"
for queue in default-parent-queue default-queue; do
  retry kubectl patch queue "${queue}" --type=merge \
    -p '{"spec":{"resources":{"gpu":{"quota":1024,"limit":-1,"overQuotaWeight":1}}}}'
done

log "Waiting for KAI's components"
kubectl wait --for=condition=Available deployment --all -n "${KAI_NAMESPACE}" --timeout=300s

log "KAI Scheduler is ready"
kubectl get pods -n "${KAI_NAMESPACE}"
echo
kubectl get queues
