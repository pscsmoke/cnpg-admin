#!/usr/bin/env bash
# Creates the kind cluster the e2e tests run on: CNPG, cert-manager, the
# Barman Cloud plugin and an S3 server. Safe to run again.
#
# It only ever uses its own kubeconfig ($E2E_KUBECONFIG), never ~/.kube/config.
set -euo pipefail

: "${KIND:?}" "${E2E_CLUSTER:?}" "${E2E_KUBECONFIG:?}" "${E2E_NODE_IMAGE:?}"
: "${CNPG_MANIFEST:?}" "${CERTMANAGER_MANIFEST:?}" "${BARMAN_MANIFEST:?}"
here=$(cd "$(dirname "$0")" && pwd)

mkdir -p "$(dirname "$E2E_KUBECONFIG")"
if "$KIND" get clusters 2>/dev/null | grep -qx "$E2E_CLUSTER"; then
  "$KIND" export kubeconfig --name "$E2E_CLUSTER" --kubeconfig "$E2E_KUBECONFIG"
else
  "$KIND" create cluster --name "$E2E_CLUSTER" --image "$E2E_NODE_IMAGE" \
    --config "$here/kind.yaml" --kubeconfig "$E2E_KUBECONFIG" --wait 120s
fi

k() { kubectl --kubeconfig "$E2E_KUBECONFIG" --context "kind-$E2E_CLUSTER" "$@"; }

k taint nodes --all node-role.kubernetes.io/control-plane- 2>/dev/null || true

# Server-side apply: the CNPG CRDs are too big for client-side annotations.
k apply --server-side --force-conflicts -f "$CNPG_MANIFEST" >/dev/null
k apply --server-side --force-conflicts -f "$CERTMANAGER_MANIFEST" >/dev/null
k apply -f "$here/s3.yaml" >/dev/null

k -n cert-manager rollout status deploy --timeout=300s
k -n cnpg-system rollout status deploy/cnpg-controller-manager --timeout=300s

# cert-manager's webhook can refuse calls for a moment after its rollout.
for i in $(seq 30); do
  if out=$(k apply --server-side --force-conflicts -f "$BARMAN_MANIFEST" 2>&1); then break; fi
  if [ "$i" = 30 ]; then echo "$out" >&2; exit 1; fi
  sleep 2
done
k -n cnpg-system rollout status deploy/barman-cloud --timeout=300s
k -n s3 rollout status deploy/s3 --timeout=300s

# Pull the big images now, on every node at once, so tests time the operator
# and not the registry. This comes last so it does not slow the pulls above.
# A failed pull only makes a test slower: the kubelet tries again.
pulls=()
for node in $("$KIND" get nodes --name "$E2E_CLUSTER"); do
  (for image in ${E2E_IMAGES:-}; do
    docker exec "$node" crictl pull "$image" >/dev/null || echo "could not pull $image on $node" >&2
  done) &
  pulls+=($!)
done
wait "${pulls[@]}"
