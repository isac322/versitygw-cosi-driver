# Changelog

All notable changes to versitygw-cosi-driver will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Changed

- Updated the pinned COSI `v1alpha2` controller and sidecar staging images to
  commit `bd88432` (`v20261216-controllerv0.2.0-rc1-406-gbd88432`), which
  includes the upstream `BucketClaim` deletion requeue fix (COSI PR #471).
  Removed the `BucketClaim` annotation workaround from E2E tests and the README.

## [0.8.0-rc.2] - 2026-12-17

### Added

- Provision access through VersityGW standalone IAM and store issued keys in
  namespaced Kubernetes Secrets so grant retries return the same credentials.
- Assert the expected owner of an existing bucket on static import with
  `Bucket.spec.parameters.expectedBucketOwner`.
- Configure a separate S3 endpoint and path or virtual-hosted addressing for
  workloads. Management traffic still uses the configured S3 API endpoint
  with path-style addressing.
- Document how to rotate credentials with a replacement `BucketAccess`.
- Configure bucket versioning, tags, and CORS through `BucketClass` parameters.
  Provisioning preserves unrelated tags, and static imports verify requested
  settings without modifying the bucket.
- Scope object access and listings to a literal directory with the
  `BucketAccessClass` `objectPrefix` parameter.

### Fixed

- Reject grant retries that change the recorded buckets, access modes, or
  parameters when Kubernetes grant state is enabled. Remove new pending grant
  records when the account belongs to another owner.
- Reject revocation in a different identity mode instead of reporting success
  while the original credentials remain active.
- Keep environment-provided credential values out of command-line help.
- Revoke validates the S3/KEY scope and processes each distinct bucket once.
  Grant rejects foreign policy statements that share its statement ID, and
  revoke leaves them intact.
- S3 credential errors return `FailedPrecondition` and access denials return
  `PermissionDenied`, including bucket deletion owner checks. RPC errors no
  longer include raw gateway responses.
- Endpoint URLs reject userinfo, queries, and fragments. The advertised S3
  endpoint and region must each fit in 128 bytes, and encoded COSI parameters
  must fit in 4096 bytes.
- Grant rejects policies over 20,480 bytes after JSON compaction before writing.
- Socket startup preserves live listeners, regular files, and symlinks. The
  deployment gives both containers the same `COSI_ENDPOINT`, and the driver
  stops gRPC forcibly if it cannot drain requests within 15 seconds.
- `DriverGrantBucketAccess` now reads back each changed bucket policy after
  `PutBucketPolicy` and fails with `FailedPrecondition` when the gateway did not
  persist the statement (for example `--nometa` or an S3 proxy without a meta
  bucket). Newly created accounts are rolled back with a detached timeout when
  no bucket policy was modified yet.
- Same-account grant and revoke calls are serialized so a rollback on a failed
  grant cannot delete an account reused by a concurrent retry.
- `DriverRevokeBucketAccess` now skips rewriting a corrupt/invalid JSON bucket
  policy instead of failing before deleting the access account.
- `DeleteBucket` now treats `NotFound` and bare HTTP 404 responses as already
  deleted, matching `NoSuchBucket`.

## [0.8.0-rc.1] - 2026-12-15

This release supports COSI `v1alpha2` only. Clusters on COSI `v1alpha1` should
stay on app 0.7.x and chart 0.5.x (branch `release-0.7`). There is no in-place
upgrade; see the README for the migration steps.

### Added

- COSI `v1alpha2` support: `DriverGenerateBucketId`, `DriverGetBucket` for
  static provisioning of existing buckets, and `DriverGenerateBucketAccessId`.
- Multi-bucket access: one BucketAccess can grant a single credential to
  several buckets.
- Per-bucket access modes. Object data, object metadata, and bucket metadata
  are mapped to scoped S3 policy actions, and `ANY` grants nothing.

### Changed

- **Breaking:** the driver speaks the COSI `v1alpha2` gRPC API and no longer
  works with the `v1alpha1` sidecar. The Helm chart and Kustomize manifests
  now use `objectstorage.k8s.io/v1alpha2` classes and pin the upstream staging
  sidecar built from COSI commit `07d69f3`, since `v1alpha2` has no upstream
  release yet.
- Access Secrets now hold flat keys (`BUCKET_NAME`, `AWS_ENDPOINT_URL`,
  `AWS_DEFAULT_REGION`, `AWS_S3_ADDRESSING_STYLE`, `AWS_ACCESS_KEY_ID`,
  `AWS_SECRET_ACCESS_KEY`) instead of the `v1alpha1` JSON document.
- Bucket policies grant only the actions the requested access modes need.
  Before, they granted `s3:*`. Statements the driver did not create are kept
  unchanged.
- Bucket and account IDs are derived from the names that COSI requests, so
  retries reuse the same bucket and credentials.
- Deleting a bucket owned by another account fails with `InvalidArgument`.
  Revoking access never deletes an account outside the driver's `ba` namespace
  or one with a role other than `user`.
- The sidecar ClusterRole is narrowed to Buckets, BucketAccesses, and Secrets.
  Deployments use the `Recreate` strategy because bucket policy updates are
  serialized inside one driver process.
- The Chainsaw E2E suite runs against the upstream `v1alpha2` CRDs and
  controller on Kubernetes v1.36.1.
- Bumped `github.com/versity/versitygw` from v1.11.0 to v1.12.0. The `auth`
  package exports and Admin API routes this driver uses are unchanged.
- Pinned the integration tests and the Chainsaw bootstrap image to VersityGW
  v1.12.0. `versity/versitygw:v1.12.0` is now published on Docker Hub, so both
  suites run the same version.
- Refreshed module dependency selections and sums for the VersityGW v1.12.0
  dependency graph.

## [0.7.0] - 2026-11-07
### Changed

- Bumped `github.com/versity/versitygw` from v1.8.0 to v1.11.0. The
  `auth` package exports and Admin API routes consumed by this driver remain
  compatible. Bucket creation now sends the configured region for
  non-`us-east-1` deployments while preserving the default region behavior.
- Pinned versitygw to v1.11.0 in integration tests
  (`integration/testmain_test.go`).
- Updated the README and test documentation to distinguish the v1.11.0
  integration binary from the v1.8.0 Chainsaw bootstrap image.
- Refreshed module dependency selections and sums required by the VersityGW
  v1.11.0 dependency graph.
- The Chainsaw bootstrap remains pinned to v1.8.0 because
  `versity/versitygw:v1.11.0` is not published in the checked Docker Hub or
  GHCR registries.

### Fixed

- Bucket creation now sends the configured region for non-`us-east-1`
  deployments while preserving the default region behavior.
## [0.6.0] - 2026-09-09

### Changed

- Bumped `github.com/versity/versitygw` from v1.6.0 to v1.8.0. The
  `auth` package exports consumed by this driver (`Account`,
  `ListUserAccountsResult`, `Role`/`RoleUser`, `ErrUserExists`,
  `ErrNoSuchUser`) remain compatible. The `Account` struct added internal
  fields (`SessionToken`, `IsSession`, `Arn`, `RoleArn`) that are omitted
  from JSON/XML wire serialization, preserving full compatibility with the
  driver's wire protocol and types. The Admin API routes used by the driver
  (`create-user`, `delete-user`, `list-users`, `change-bucket-owner`,
  `list-buckets`) and the CLI flags exercised by the integration harness
  (`--access`, `--secret`, `--port`, `--admin-port`, `--iam-dir`, `posix`)
  remain unchanged. The v1.8.0 release introduces an AWS-compatible
  standalone IAM service, STS web identity federation, and IAM policy
  Condition support; the COSI driver continues to operate seamlessly
  against VersityGW in standard S3 gateway mode with IAM enabled.
- Pinned versitygw to v1.8.0 in integration tests
  (`integration/testmain_test.go`) and Chainsaw E2E bootstrap
  (`test/chainsaw/bootstrap/versitygw.yaml`).
- Updated the README compatibility row to state that this driver is
  integration-tested against VersityGW 1.8.x.
- Bumped Go toolchain to 1.27 (updating `go.mod`, `Dockerfile`, and
  `.golangci.yml`).
- Upgraded direct dependencies to latest versions:
  - `github.com/KimMachineGun/automemlimit` from v0.7.5 to v1.0.0
  - `github.com/aws/aws-sdk-go-v2` from v1.42.1 to v1.46.0
  - `github.com/aws/aws-sdk-go-v2/config` from v1.32.30 to v1.33.3
  - `github.com/aws/aws-sdk-go-v2/credentials` from v1.19.29 to v1.20.3
  - `github.com/aws/aws-sdk-go-v2/service/s3` from v1.105.2 to v1.112.0
  - `github.com/aws/smithy-go` from v1.27.4 to v1.28.1
  - `github.com/stretchr/testify` from v1.11.1 to v1.12.1
  - `google.golang.org/grpc` from v1.82.1 to v1.83.2
- Upgraded GitHub Actions tooling: `sigstore/cosign-installer` from v3 to v4.
- Modernized error handling in `internal/driver` and `internal/versitygw`
  using standard library `errors.AsType`.

### Fixed

- Restricted the Helm `bucketAccessClass.authenticationType` schema to `Key`
  because VersityGW does not support COSI `IAM` authentication, and updated
  the Kustomize driver image tag from `0.2.0` to `0.5.1`.
- Corrected `BucketAccessClass.authenticationType` from `KEY` to `Key` in
  Helm values, Helm schema, Helm documentation, and the Kustomize component.
  COSI maps this field case-sensitively, so `KEY` caused
  `UnknownAuthenticationType` during `BucketAccess` grants. Added an
  `internal/deploy` regression test to keep shipped manifests aligned with
  COSI enum names. Fixes #60.

## [0.5.1] - 2026-07-01

### Changed

- Bumped `github.com/versity/versitygw` from v1.5.0 to v1.6.0. The
  `auth` package exports consumed by this driver (`Account`,
  `ListUserAccountsResult`, `Role`/`RoleUser`, `ErrUserExists`,
  `ErrNoSuchUser`) are unchanged between v1.5.0 and v1.6.0. The v1.6.0
  release migrates internal HTTP routing from Fiber v2 to v3 and adds
  static website hosting; both are scoped to `s3api/` and
  `cmd/versitygw/`, neither of which the driver imports. Admin API
  routes used by the driver (`create-user`, `delete-user`,
  `list-users`, `change-bucket-owner`, `list-buckets`) and the CLI
  flags exercised by the integration harness (`--access`, `--secret`,
  `--port`, `--admin-port`, `--iam-dir`, `posix`) remain unchanged.
- Also bumped indirect `aws-sdk-go-v2/feature/s3/transfermanager`
  v0.2.10 → v0.2.11, pulled in by the versitygw v1.6.0 upgrade.
- Pinned versitygw to v1.6.0 in integration tests
  (`integration/testmain_test.go`) and Chainsaw E2E bootstrap
  (`test/chainsaw/bootstrap/versitygw.yaml`).
- Widened the README compatibility row from `VersityGW | 1.5.x` to
  `VersityGW | 1.0.8+ (integration-tested against 1.6.x)`. Verified by
  compiling a minimal consumer that exercises every symbol the driver
  imports from `versitygw/auth` against every published tag from
  v1.0.0 to v1.6.0. v1.0.0–v1.0.7 fail because
  `auth.ListUserAccountsResult` was introduced in v1.0.8; v1.0.8 and
  every subsequent release keep the Go symbol set, admin API routes
  (`/create-user`, `/delete-user`, `/list-users`,
  `/change-bucket-owner`, `/list-buckets`), and CLI flags (`--access`,
  `--secret`, `--port`, `--admin-port`, `--iam-dir`, `posix`) that the
  driver depends on. Later additions such as `OPTIONS` handlers for
  admin routes (v1.1.0) and the `ProjectID` field on `auth.Account`
  (v1.5.0) are purely additive and do not affect the driver.

## [0.5.0] - 2026-06-18

### Changed

- Bumped `github.com/versity/versitygw` from v1.4.1 to v1.5.0. The
  `auth` package exports consumed by this driver (`Account`,
  `ListUserAccountsResult`, `Role`/`RoleUser`, `ErrUserExists`,
  `ErrNoSuchUser`) are unchanged; the "global error refactoring" in
  the v1.5.0 changelog is internal to versitygw. Admin API routes used
  by the driver (`create-user`, `delete-user`, `list-users`) and S3
  `PutBucketPolicy` are wire-compatible.
- Pinned versitygw to v1.5.0 in integration tests
  (`integration/testmain_test.go`) and Chainsaw E2E bootstrap
  (`test/chainsaw/bootstrap/versitygw.yaml`).
- Updated README compatibility row to `VersityGW | 1.5.x`.
- Refreshed every module explicitly required by `go.mod` (direct and
  indirect `require` entries) to its current minor/patch via
  `go get -u ./...`, a targeted `go get github.com/rogpeppe/go-internal@v1.15.0`,
  and `go mod tidy`. Verified by intersecting the update candidates
  from `go list -m -u -mod=readonly all` with the module paths
  explicitly listed in `go.mod`'s `require` blocks; the intersection
  is empty. Deeper transitives that are not explicitly required from
  this `go.mod` cannot be pinned without adding artificial top-level
  requirements for modules this driver does not directly use, so
  they were left as resolved by the dependency graph.

  Notable jumps: `aws-sdk-go-v2` v1.41.6→v1.42.0 (service/s3
  v1.100.0→v1.104.0), `aws/smithy-go` 1.25.1→1.27.2,
  `google.golang.org/grpc` 1.80.0→1.81.1,
  `google.golang.org/genproto` promoted from the legacy 2020 stub to
  the current cut to resolve an `rpc/status` ambiguous-import
  collision with `google.golang.org/genproto/googleapis/rpc`,
  `valyala/fasthttp` 1.70.0→1.71.0 (aligns with the versitygw v1.5.0
  compatibility note), `golang.org/x/{crypto,net,sys,text}` all to
  current.
- Bumped the Chainsaw E2E test tool pin in the `Makefile` from
  v0.2.14 to v0.2.15 (latest upstream), and updated the active
  Chainsaw references in `test/chainsaw/chainsaw-config.yaml`,
  `test/chainsaw/README.md`, and `docs/tests/e2e-tests.md`.
  `docs/plans/chainsaw-migration-plan.md` is left at v0.2.14
  intentionally - it is a historical migration-plan snapshot,
  not an active runtime reference.
- Bumped indirect `github.com/rogpeppe/go-internal` from v1.14.1
  to v1.15.0.
- `integration/testmain_test.go` now installs the pinned versitygw
  (`versityGWVersion = "v1.5.0"`) into a per-run temporary GOBIN
  and prepends it to PATH before running the suite, replacing the
  previous "skip install if any `versitygw` is on PATH" behavior.
  This prevents a stale local binary - or any developer/CI-configured
  GOBIN - from silently masking the version under test. Go's build
  cache makes the install near-instant once cached.
- Migrated the COSI gRPC type module from the archived
  `sigs.k8s.io/container-object-storage-interface-spec v0.1.0`
  (kubernetes-retired) to the kubernetes-sigs monorepo sub-module
  `sigs.k8s.io/container-object-storage-interface/proto v0.2.2`. The
  generated Go package name (`cosi`), service descriptors
  (`cosi.v1alpha1.Identity`, `cosi.v1alpha1.Provisioner`), and every
  message / enum consumed by this driver (`DriverCreateBucketRequest`,
  `Protocol_S3`, `S3SignatureVersion_S3V4`, `AuthenticationType_Key`,
  ...) are wire-compatible for the methods and fields this driver
  touches (same proto service descriptors, message types, and field
  numbers; only the generated Go boilerplate differs as expected for
  a newer protoc-gen-go). The gRPC wire protocol toward upstream COSI
  controllers is unchanged.
- Embedded `cosi.UnimplementedIdentityServer` and
  `cosi.UnimplementedProvisionerServer` in `IdentityServer` and
  `ProvisionerServer` to satisfy the forward-compatible
  `mustEmbedUnimplementedXxxServer` pattern introduced by the
  protoc-gen-go used to regenerate v0.2.2. The embed only contributes
  a marker method and stub RPCs (immediately shadowed by the concrete
  implementations); no behavior change.
- Replaced links pointing at the archived
  `container-object-storage-interface-spec` repository with links to
  the active monorepo, across the root README, the Helm chart README,
  and the Test Strategy doc. The dev.to article snapshot at
  `marketing/devto/001-cosi-tutorial.md` is intentionally left
  unchanged - it is a published-post archive, not active
  documentation.

## [0.4.0] - 2026-04-21

### Added

- `.github/workflows/release-verifier.yaml` builds and pushes the Chainsaw e2e
  verifier image to GHCR (`ghcr.io/isac322/versitygw-cosi-driver/verifier`) on
  master changes under `test/chainsaw/verifier/**`. `setup.sh` pulls the
  resulting `:latest` tag, saving ~35s per e2e run over rebuilding locally.
- `idle` mode (and default no-op first-arg behavior) in the verifier
  `entrypoint.sh` that runs `sleep infinity`, enabling recovery tests to
  provision one long-lived verifier Pod and drive S3 checks via
  `kubectl exec` instead of spawning a fresh Job per verification.
- `test/chainsaw/bootstrap/cosi-controller-regen.sh` script to regenerate
  the pre-rendered `cosi-v<version>-crds.yaml` /
  `cosi-v<version>-controller.yaml` manifests used by the e2e install
  path when bumping COSI versions.
- `make test-e2e-main-only` and `make test-e2e-recovery-only` Makefile
  targets that provision their own kind cluster (`versitygw-cosi-chainsaw-main`
  / `-recovery`) with independent project-local kubeconfigs
  (`.e2e-kubeconfig-main`, `.e2e-kubeconfig-recovery`). Enables running
  either suite in isolation and backs the parallel `make test-e2e-all`.
- `internal/config` package with `Config` struct, `Validate`, and `ApplyDefaults`
  for testable configuration validation (extracted from inline main.go logic).
- Test pyramid documentation under `docs/tests/` defining unit, component,
  integration, and E2E test strategies with TC-U/TC-C/TC-I/TC-E identifiers.
- Unit tests covering config validation, driver name behavior, bucket ID
  generation, credential mapping, protocol construction, and request validation.
- Component tests using real gRPC server + mocked S3/Admin HTTP servers to
  verify RPC contract, idempotency, error codes, and cleanup behavior.
- Integration tests covering S3/Admin API interactions with real VersityGW
  process, including IAM auth rejection, single-user mode detection, and
  connectivity failures.
- E2E test suite using Kyverno Chainsaw (`test/chainsaw/`), aligning with
  the upstream COSI conformance testing pattern. Covers 27 test cases across
  lifecycle, secret validation, Pod consumption, error, recovery, and
  multi-access scenarios. In-cluster verifier image bundles `amazon/aws-cli`
  + `jq` for declarative S3 assertions.
- `make test-e2e`, `make test-e2e-setup`, `make test-e2e-teardown`,
  `make test-e2e-recovery`, `make test-e2e-all`, `make test-e2e-keep`, and
  `make install-chainsaw` Makefile targets.
- CONTRIBUTING.md, SECURITY.md, and CODE_OF_CONDUCT.md for community guidelines.
- Helm chart keywords and enriched description for Artifact Hub / `helm search`
  discoverability.

### Changed

- Bumped `github.com/versity/versitygw` from v1.3.1 to v1.4.0. No API changes in
  the `auth` package, admin API routes, or CLI flags consumed by this driver.
- Pinned versitygw version to 1.4.0 in integration tests
  (`integration/testmain_test.go`) and Chainsaw E2E bootstrap
  (`test/chainsaw/bootstrap/versitygw.yaml`), replacing previous `@latest` /
  `latest` references for reproducible CI runs.
- Fixed VersityGW compatibility entry in `README.md` from `0.x` to `1.4.x`.
- `DriverCreateBucket` now rejects unsupported `parameters` in the request with
  `INVALID_ARGUMENT`. The driver does not accept any parameters.
- Refactored `main.go` to use `internal/config.Config` struct for flag binding and
  validation instead of inline variable declarations and ad-hoc checks.
- `testutil.StartVersityGW` readiness timeout increased from 10s to 30s to reduce
  flakiness when many instances start in parallel.
- README.md overhauled for promotion readiness: added "Why?" section, compatibility
  matrix, end-to-end Quick Start with kubectl output, Mermaid architecture diagram,
  troubleshooting guide, alternatives comparison, and Kustomize install instructions.
- Helm Quick Start now uses OCI registry (`oci://ghcr.io/...`) instead of local path.
- `make test-e2e-all` now dumps cluster diagnostics (pods, events, jobs,
  failing-pod describes, chainsaw-namespace pod logs with `--previous`, and
  driver/controller/versitygw logs) before teardown when tests fail, so
  transient CI failures can be root-caused from cluster state that would
  otherwise be lost. New `make test-e2e-diagnose` target wraps the script.
- Chainsaw `--parallel` is now driven by the `CHAINSAW_PARALLEL` Makefile
  variable (defaults to `nproc` capped at 2). The cap is deliberately low:
  local runs at parallel 8 tripped three tests on BucketAccess status
  asserts (tc-e-008/044/060), parallel 4 still tripped tc-e-060 on a
  re-run, and parallel 2 is the highest value observed reliably green
  against COSI v0.2.2's optimistic-concurrency races (upstream #79/#227).
  Smaller hosts fall through to their `nproc` value; revisit once the
  upstream controller improves.
- Chainsaw non-assert timeouts tightened: delete/error/exec 2m → 60s,
  cleanup 3m → 90s. `assert` stays at 3m because the recovery tests'
  post-restart `new-provisioning-works-after-restart` step reconciles
  in 120–130s locally (cold-path COSI reconcile after driver restart).
- `cleanup.sh` `MIN_ITERS` reduced from 5 to 2 (real finalizer-stranding
  cases already loop on their own; 5 was adding ~3s × 25 tests of idle
  work) and recovery-mode `kubectl rollout status --timeout` 60s → 30s.
- Replaced fixed sleep-and-poll loops in `tc-e-002`, `tc-e-009`, and
  `tc-e-010` with Chainsaw assert/error retries backed by the new bounded
  timeouts. Happy path returns as soon as the state is reached instead of
  burning a worst-case sleep budget.
- Recovery `tc-e-050-driver-restart` now provisions a single long-running
  verifier Pod and drives PutObject/GetObject checks via `kubectl exec`,
  replacing three per-verification Jobs. Saves ~40s per run on the
  Pod-scheduling + Job-status-reflection overhead.
- Recovery `kubectl rollout status --timeout` tightened from 120s to 60s
  (happy path is 10–20s), and recovery asserts given explicit 30s timeouts.
- E2E driver image build in CI uses `docker buildx --cache-to=type=gha`
  (via the existing Buildx builder added in the e2e job), saving ~45s on
  cache hit. Local setup.sh falls back to plain `docker build` when no
  Buildx builder is configured.
- E2E setup now pulls the prebuilt verifier image from GHCR by default
  (`ghcr.io/isac322/versitygw-cosi-driver/verifier:latest`), saving ~35s
  vs rebuilding per run. Override with `VERIFIER_SRC=build` to force a
  local rebuild; the pull path also falls back to a local build if the
  image is unavailable.
- COSI v0.2.2 CRDs and controller manifests are now pre-rendered and
  committed under `test/chainsaw/bootstrap/cosi-v0.2.2-*.yaml`; the
  install script applies them directly instead of doing `curl × 5 +
  kubectl kustomize` on every run. Regeneration lives in
  `cosi-controller-regen.sh` for version bumps.
- CI e2e job `timeout-minutes` lowered from 30 to 8; a stuck job now
  surfaces within minutes instead of burning the previous ceiling.
- Split the e2e suite across two kind clusters so the main tests and the
  recovery tests run in parallel. Locally `make test-e2e-all` uses
  `make -j2 test-e2e-main-only test-e2e-recovery-only`; in CI the single
  `e2e` job is replaced by `e2e-main` (5m timeout) and `e2e-recovery`
  (7m timeout) on independent runners. Locally measured: 335s wallclock
  (5m 35s) vs 437s if run back-to-back. CI is expected at ~5m critical
  path (main ~4m, recovery ~5m, parallel) vs ~8m single-job baseline.
  `setup.sh` now deletes any stale cluster with the same name before
  creating, making the target safe to re-run after crashes.

### Removed

- Legacy Go E2E framework (`test/e2e/*.go`, 2262 lines based on
  `sigs.k8s.io/e2e-framework`) in favor of the Chainsaw suite. `go.mod` no
  longer depends on `sigs.k8s.io/e2e-framework`, `k8s.io/api`, or
  `k8s.io/apimachinery`.
- Redundant "Collect cluster diagnostics on failure" step from the CI
  workflow; it ran after `test-e2e-all`'s teardown and produced only
  "connection refused" output. Diagnostics now live in `test/chainsaw/diagnose.sh`
  and run before teardown via the Makefile.

## [0.3.0] - 2026-03-16

### Added

- `--driver-name` CLI flag and `DRIVER_NAME` environment variable for configurable
  COSI driver name. The driver name is now a required parameter.
- Kustomize deployment support as an alternative to Helm. Base manifests include
  Deployment, ServiceAccount, ClusterRole, and ClusterRoleBinding. BucketClass and
  BucketAccessClass are available as optional kustomize components. A `default` overlay
  combines base with all components for quick setup.

### Changed

- Driver name is no longer hardcoded to `versitygw.cosi.dev`. Users must explicitly
  set the driver name via CLI flag, environment variable, or Helm `driver.name` value.

## [0.2.0] - 2026-03-16

### Added

- **Multi-user bucket policy support**: `PutBucketPolicy` now merges principals into
  existing policies instead of overwriting. Granting access to a second user no longer
  removes the first user's access.
- `GetBucketPolicy` method for retrieving and parsing bucket policies from S3.
- `RemoveBucketPolicyPrincipal` method for removing a single principal from a bucket
  policy without affecting other users. Automatically deletes the policy when the last
  principal is removed.
- `policyPrincipal` type with custom JSON unmarshaling that normalizes both single-string
  (`{"AWS": "user"}`) and array (`{"AWS": ["user1", "user2"]}`) S3 principal formats.
- Proper gRPC error codes for all provisioner operations via `mapToGRPCError` helper.
  The COSI controller can now distinguish between `AlreadyExists`, `NotFound`,
  `InvalidArgument`, `FailedPrecondition`, `Canceled`, `DeadlineExceeded`, and `Internal` errors.
- Bucket name validation in `DriverCreateBucket` enforcing S3 naming rules (3-63 chars,
  lowercase alphanumeric and hyphens, must start/end with alphanumeric). Returns
  `codes.InvalidArgument` for invalid names.
- Helm template helpers `bucketClassName` and `bucketAccessClassName` with short default
  name `versitygw` instead of release-name-based names.
- VersityGW prerequisite documentation in Helm NOTES.txt (IAM and Admin API requirements).
- `sidecar.extraArgs` support in Helm chart for passing additional flags to the
  objectstorage-sidecar container (e.g., `["--v=5"]` for verbose logging).
- Unit tests for `policyPrincipal` JSON marshaling/unmarshaling (12 cases including
  edge cases for invalid input).
- Unit tests for `validateBucketName` (21 cases covering boundary lengths, invalid
  characters, and start/end constraints).
- Unit tests for `mapToGRPCError` (13 cases covering all mapped error types including
  smithy API errors, auth errors, and context errors).
- Integration tests for multi-user bucket policy: merge, duplicate principal idempotency,
  single principal removal, last principal removal, and no-policy bucket handling.
- Integration tests for driver-level multi-user grant and selective revoke.

### Changed

- `DriverRevokeBucketAccess` now removes only the specified user's principal from the
  bucket policy instead of deleting the entire policy. Other users' access is preserved.
- `BucketClass` and `BucketAccessClass` default names changed from
  `<release-name>-versitygw-cosi-driver` to `versitygw`.
- Example manifests updated to use the new default class name `versitygw`.

### Fixed

- Revoking one user's bucket access no longer removes all other users' access to the
  same bucket.
- gRPC errors now carry proper status codes instead of `codes.Unknown`, enabling the
  COSI controller to handle errors appropriately (e.g., retry vs. fail-fast decisions).

## [0.1.0] - 2025-05-01

### Added

- Initial release of versitygw-cosi-driver.
- COSI `DriverCreateBucket` / `DriverDeleteBucket` with idempotent handling.
- COSI `DriverGrantBucketAccess` / `DriverRevokeBucketAccess` with per-user S3 credentials.
- VersityGW Admin API integration for user management (create, delete, list).
- Bucket policy management for granting S3 access.
- Helm chart with configurable VersityGW endpoints, credentials, RBAC, and sidecar.
- Integration test suite with embedded versitygw process.
- GitHub Actions CI/CD pipeline with container image and Helm chart releases.
- Dockerfile with multi-stage build and security hardening.

[Unreleased]: https://github.com/isac322/versitygw-cosi-driver/compare/app-v0.8.0-rc.2...HEAD
[0.8.0-rc.2]: https://github.com/isac322/versitygw-cosi-driver/compare/app-v0.8.0-rc.1...app-v0.8.0-rc.2
[0.8.0-rc.1]: https://github.com/isac322/versitygw-cosi-driver/compare/app-v0.7.0...app-v0.8.0-rc.1
[0.7.0]: https://github.com/isac322/versitygw-cosi-driver/compare/app-v0.6.0...app-v0.7.0
[0.6.0]: https://github.com/isac322/versitygw-cosi-driver/compare/app-v0.5.1...app-v0.6.0
[0.5.1]: https://github.com/isac322/versitygw-cosi-driver/compare/app-v0.5.0...app-v0.5.1
[0.5.0]: https://github.com/isac322/versitygw-cosi-driver/compare/app-v0.4.0...app-v0.5.0
[0.4.0]: https://github.com/isac322/versitygw-cosi-driver/compare/app-v0.3.0...app-v0.4.0
[0.3.0]: https://github.com/isac322/versitygw-cosi-driver/compare/app-v0.2.0...app-v0.3.0
[0.2.0]: https://github.com/isac322/versitygw-cosi-driver/compare/app-v0.1.0...app-v0.2.0
[0.1.0]: https://github.com/isac322/versitygw-cosi-driver/releases/tag/app-v0.1.0
