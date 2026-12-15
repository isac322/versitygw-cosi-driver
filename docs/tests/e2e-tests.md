# E2E Tests

The Chainsaw suite runs the full COSI v1alpha2 stack in Kubernetes: the COSI
controller, the sidecar and driver, and VersityGW. It checks the Kubernetes
resources and the S3 effects of provisioning, granting access, and deletion.

## Running

From the repository root, run:

```bash
# Set up isolated clusters for the main and recovery suites and tear them down.
make test-e2e-all

# Iterate on one cluster.
make test-e2e-setup
make test-e2e           # main suite (27 cases)
make test-e2e-recovery  # serial recovery suite (2 cases)
make test-e2e-teardown
```

The `e2e-main` and `e2e-recovery` CI jobs build both images from their checkout.
For setup requirements and troubleshooting commands, see the
[Chainsaw README](../../test/chainsaw/README.md).

## Test conventions

- Each case gets a fresh namespace. Class definitions are cluster-scoped and
  shared unless a case needs its own class.
- A claim is ready when `status.readyToUse` is true and
  `status.boundBucketName` identifies its Bucket. The Bucket's
  `status.bucketID` identifies the backend bucket.
- An access is ready when its `Provisioned` condition is `True`. The pinned
  sidecar does not set `BucketAccess.status.readyToUse` to true.
- Jobs mount a Secret as files, without admin credentials, for application S3
  requests. The verifier reads `BUCKET_NAME`, `AWS_ENDPOINT_URL`,
  `AWS_DEFAULT_REGION`, `AWS_S3_ADDRESSING_STYLE`, `AWS_ACCESS_KEY_ID`, and
  `AWS_SECRET_ACCESS_KEY`. It configures the AWS CLI for path-style requests.
- Admin jobs seed data and independently check gateway state. Delete cases
  use normal Kubernetes deletion, without removing finalizers or deleting the
  backend bucket through the admin API. Revocation cases save old credentials
  in a separate Secret so they can test the revoked key after deletion.
- Cleanup deletes accesses before claims. The Retain cases intentionally leave
  their backend buckets and Bucket objects for disposal with the test cluster.

## Test cases

Each TC-E ID maps to one directory below `test/chainsaw/tests/` or
`test/chainsaw/recovery/`.

### Lifecycle (`tests/tc-e-00*`, `tests/tc-e-010-*`)

- **TC-E-001** — The default BucketClass selects this driver and uses `Delete`.
- **TC-E-002** — A dynamic claim creates a bound Bucket and a real S3 bucket.
- **TC-E-003** — Claim status reports the bound Bucket and S3 protocol; the
  Bucket records the backend ID derived from the claim UID.
- **TC-E-004** — The default BucketAccessClass uses `Key` and permits multiple buckets.
- **TC-E-005** — A successful access grant populates all six flat S3 Secret keys.
- **TC-E-006** — Access status identifies the bound Bucket and matches the Secret's access key.
- **TC-E-007** — Deleting a BucketAccess removes the Secret and the gateway user.
- **TC-E-008** — A formerly valid key fails with `InvalidAccessKeyId` after revoke;
  the bucket is still reachable by the admin.
- **TC-E-009** — Deleting a claim for an empty bucket removes the BucketClaim
  and Bucket objects. An admin `HeadBucket` succeeds before deletion and returns
  not found afterward.
- **TC-E-010** — Provision a bucket and key, write, read, list, and remove an object,
  revoke the key, then delete the empty backend bucket.

### Secret validation (`tests/tc-e-02*`)

- **TC-E-020** — The Secret belongs to the BucketAccess in the same namespace.
- **TC-E-021** — Flat Secret fields identify the bound bucket, expected endpoint
  and region, and path-style addressing.
- **TC-E-022** — Both flat key credential fields decode to nonempty values.
- **TC-E-023** — A Pod using only the issued key can call `HeadBucket`.

### Pod consumption (`tests/tc-e-03*`)

- **TC-E-030** — A Pod writes an object with write-only access; the admin reads
  back the exact bytes.
- **TC-E-031** — A Pod reads bytes seeded by the admin with `GetObject`.
- **TC-E-032** — A Pod finds the seeded keys with `ListObjectsV2`.

### Error scenarios (`tests/tc-e-04*`)

- **TC-E-040** — A claim reports a missing BucketClass and binds when the class is created.
- **TC-E-041** — The driver rejects `ServiceAccount` authentication. The access
  reports `Provisioned=False` with reason `NonRetryableDriverError`; the
  reserved Secret contains no credentials.
- **TC-E-042** — An access reports a missing claim and provisions after the claim is created.
- **TC-E-043** — The driver rejects unknown class parameters without creating a backend bucket.
- **TC-E-044** — Claim deletion waits for a live access. Revoking it removes the
  Secret and gateway user. Once the access is gone, the test adds and removes
  the access-reference annotation to requeue the claim on COSI `07d69f3`. It
  then verifies that the claim, Bucket object, and S3 bucket are gone.

### Recovery (`recovery/tc-e-05*`)

- **TC-E-050** — Replacing the driver/sidecar Pod preserves existing data and
  credentials, and new claims and accesses work after restart.
- **TC-E-051** — Replacing the COSI controller Pod preserves existing data and
  credentials, and new claims and accesses work after restart.

### Access and retention (`tests/tc-e-06*`)

- **TC-E-060** — Two independent keys on one bucket can read each other's writes.
- **TC-E-061** — Revoking one key leaves the other able to read and write.
- **TC-E-062** — With `Retain`, deleting a dynamic claim keeps the Bucket and
  its S3 object.
- **TC-E-063** — One access grants a shared key for two buckets. A Pod can read
  but not write the read-only bucket, and write but not read the write-only
  bucket. Revocation removes both Secrets and the gateway user.
- **TC-E-064** — The admin seeds a bucket before COSI imports it. The claim binds
  to the static Bucket, a Pod reads the existing data, and deleting the claim
  leaves the data intact under `Retain`.

## Version compatibility

| Component | E2E pin |
| --- | --- |
| COSI CRDs | `objectstorage.k8s.io/v1alpha2` from upstream commit `07d69f3` |
| COSI controller and sidecar | Staging tag `v20261214-controllerv0.2.0-rc1-397-g07d69f3` |
| Kubernetes | v1.36.1 `kindest/node` image pinned by digest, with kind v0.32.0 |
| VersityGW | `versity/versitygw:v1.12.0`, matching the integration test version |
| Chainsaw | v0.2.15 |

The COSI CRD schemas use the CEL format library, which requires Kubernetes
v1.32 or later. The suite uses the pinned v1.36.1 cluster, not kind's default
image. Chainsaw's local `Test` files use the runner's own API schema; all COSI
resources installed or created by this suite use v1alpha2.

## Summary

| ID range | Area | Count |
| --- | --- | ---: |
| TC-E-001–010 | Lifecycle | 10 |
| TC-E-020–023 | Secret validation | 4 |
| TC-E-030–032 | Pod consumption | 3 |
| TC-E-040–044 | Error scenarios | 5 |
| TC-E-050–051 | Recovery | 2 |
| TC-E-060–064 | Access and retention | 5 |
| **Total** | | **29** |
