#!/usr/bin/env bash
# Install the pinned COSI v1alpha2 CRDs and controller from checked-in bundles.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

echo ">>> Applying pre-rendered COSI CRDs"
kubectl apply -f "$SCRIPT_DIR/cosi-v1alpha2-07d69f3-crds.yaml"
kubectl wait --for=condition=Established --timeout=60s \
  crd/bucketaccessclasses.objectstorage.k8s.io \
  crd/bucketaccesses.objectstorage.k8s.io \
  crd/bucketclaims.objectstorage.k8s.io \
  crd/bucketclasses.objectstorage.k8s.io \
  crd/buckets.objectstorage.k8s.io

echo ">>> Applying pre-rendered COSI controller"
kubectl apply -f "$SCRIPT_DIR/cosi-v1alpha2-07d69f3-controller.yaml"

echo ">>> Waiting for COSI controller to be Ready"
kubectl wait --for=condition=available --timeout=120s \
  deployment/container-object-storage-controller \
  -n container-object-storage-system
