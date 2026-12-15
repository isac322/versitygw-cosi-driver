#!/usr/bin/env bash
# Let COSI finish revoking accesses before deleting their claims. If cleanup
# stalls, keep the resources available for diagnosis rather than stripping
# finalizers or deleting the underlying bucket out of band.
set -euo pipefail

if (( $# != 1 && $# != 3 )); then
  echo "usage: $0 <test-namespace> [<deployment-namespace> <deployment-name>]" >&2
  exit 2
fi
NS="$1"
if [[ "$NS" != chainsaw-* ]]; then
  echo "Refusing to clean up non-Chainsaw namespace: $NS" >&2
  exit 2
fi

if (( $# == 3 )); then
  kubectl rollout status "deployment/$3" -n "$2" --timeout=25s
fi

kubectl delete bucketaccess --all -n "$NS" --timeout=30s
kubectl delete bucketclaim --all -n "$NS" --timeout=30s
kubectl delete namespace "$NS" --wait=false --ignore-not-found
