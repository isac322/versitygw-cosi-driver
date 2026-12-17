# E2E tests (Kyverno Chainsaw)

The suite tests the COSI v1alpha2 driver, controller, sidecar, and VersityGW on
kind. The [test catalog](../../docs/tests/e2e-tests.md) lists all 29 cases.

## Requirements

- Docker, kind v0.32.0, kubectl, Helm, jq, and curl
- Chainsaw v0.2.15 (`make install-chainsaw` installs the Linux amd64 binary;
  on other platforms, install the matching binary first)

For rootless Docker on Arch or Manjaro, set `DOCKER_HOST` to the address of
its daemon (for example, `tcp://localhost:2375`).

## Running

```bash
# Set up separate kind clusters, run both suites, and tear down.
make test-e2e-all

# Iterate on a local cluster.
make test-e2e-setup
make test-e2e           # 27 main cases
make test-e2e-recovery  # 2 serial restart cases
make test-e2e-teardown

# Keep the main cluster for inspection.
make test-e2e-keep
export KUBECONFIG="$PWD/.e2e-kubeconfig-main"
make test-e2e-diagnose
make test-e2e-teardown
```

Setup builds the driver and verifier from the checkout and loads both images
into kind. To use a known compatible v1alpha2 verifier instead, pass its image
reference as `VERIFIER_SRC` when running setup.

## Layout

- `bootstrap/`: pinned CRD/controller bundles, the gateway, and shared classes.
- `verifier/`: AWS CLI image, with separate commands for issued keys and admin checks.
- `tests/`: main cases, each using an isolated namespace.
- `recovery/`: serial cases that restart shared Deployments.
- `kind-config.yaml`: pins both nodes to Kubernetes v1.36.1.

## Regenerating the COSI bundles

Run `./test/chainsaw/bootstrap/cosi-controller-regen.sh` with kubectl
(Kustomize v5.8.1) and access to GitHub. With no arguments, it reproduces the
bundles for commit `bd88432`. To change the pin, pass the full upstream SHA
and the matching controller image tag:

```text
./test/chainsaw/bootstrap/cosi-controller-regen.sh <full-upstream-sha> <controller-image-tag>
```

When the SHA changes, update the two bundle paths in
`bootstrap/cosi-controller-install.sh`. The installer waits for all five CRDs
to reach `Established` before applying the controller bundle.
