# Integration Tests

Run `make integration-test` to test the COSI v1alpha2 driver against a real VersityGW process. The tests call the provisioner RPC methods directly and check both gRPC status codes and storage behavior. They use signed S3 requests to verify permissions and the VersityGW Admin API to inspect accounts. Kubernetes resources, Unix socket transport, and the sidecar are covered outside this suite.

`testutil.StartVersityGW(t)` starts an isolated POSIX-backed gateway for each test, with its own data directory, root credentials, S3 and Admin API ports, and file-backed IAM (`--iam-dir`). Test cleanup stops the process and removes its data. Tests run in parallel and use `testify/require` for assertions.

## Test Cases

| ID | Test | Expected behavior |
| --- | --- | --- |
| TC-I-001–002 | `TestCreateBucketIdempotentAndCollision` | Create returns S3 bucket info. Replaying Create preserves data. An existing bucket owned by another account returns `AlreadyExists` and is unchanged. |
| TC-I-003–004 | `TestDeleteBucketOwnerAndEmptiness` | Delete returns `FailedPrecondition` for a non-empty bucket without removing its data, `InvalidArgument` for a foreign-owned bucket, and succeeds for empty or missing buckets. |
| TC-I-006 | `TestGetBucket` | Get returns path-style S3 info for a dotted static bucket and `NotFound` for a missing bucket without creating one. |
| TC-I-020–023 | `TestObjectCRUD`, `TestObjectListAfterCRUD` | Granted credentials can put, read, list, and delete objects in the granted bucket. |
| TC-I-024 | `TestObjectOverwrite`, `TestObjectLargeFile` | Granted credentials can replace object content and transfer a 1 MiB object intact. |
| TC-I-028 | `TestGrantAccessModes` | Signed data, object-tag, and bucket-tag operations obey the configured read and write modes. `ANY` adds no permissions. |
| TC-I-029 | `TestGrantMetadataOnlyRead` | Object metadata read grants `GetObjectTagging` but not `GetObject` or `GetObjectAttributes`. |
| TC-I-030–032 | `TestRevokedAccessDenied` | Revoked keys return `InvalidAccessKeyId` on read and write. Removing the last statement deletes the bucket policy. |
| TC-I-033–034 | `TestRevokeIsIdempotentAndPreservesOtherAccess` | Revoke skips a missing bucket, removes the matching statement, preserves another grantee's access, and succeeds again on replay. |
| TC-I-041 | `TestGrantMultiBucket` | One key gets read-only access to one bucket and write-only access to another. It cannot read a third bucket. |
| TC-I-042 | `TestGrantReplay` | A new server instance returns the same working credentials with the bucket list reversed. Only one IAM account exists. |
| TC-I-043 | `TestGrantRecoversPartial` | Grant reuses the secret of an existing user with no policy and restores usable access. |
| TC-I-044 | `TestGrantAndRevokeLeaveForeignAccountUnchanged` | Grant returns `AlreadyExists` for a pre-existing admin account. Revoke leaves the account and its policy intact. |
| TC-I-060 | `TestGrantMissingBucketDoesNotCreateAccount` | A missing bucket in a multi-bucket request returns `NotFound` before any IAM or policy changes. |

The suite also exercises the underlying gateway client directly:

| ID | Test | Expected behavior |
| --- | --- | --- |
| TC-I-071 | `TestGetUserReturnsStoredSecret`, `TestCreateUserAlreadyExists`, `TestDeleteUser`, `TestDeleteUserNotFound`, `TestListUsers` | The Admin API returns the stored secret, reports duplicate accounts, deletes accounts idempotently, and lists users. |
| TC-I-072 | `TestClientCreateBucketIdempotentAndCollision`, `TestClientHeadBucket`, `TestClientDeleteBucket`, `TestListBuckets` | The client distinguishes bucket collisions, missing buckets, non-empty buckets, and permission denials, including owner check failures. |
| TC-I-073 | `TestClientPolicyPreservesUnmanaged` | Setting and removing a managed statement preserves the exact bytes and effective permissions of an unmanaged conditional statement. |
| TC-I-074 | `TestClientPolicyTooLarge` | A policy update past VersityGW's 20,480-byte limit returns the typed size error and leaves the previous policy intact. |

## VersityGW Version Compatibility

### TC-I-070: Current integration version

`integration/testmain_test.go` installs
`github.com/versity/versitygw/cmd/versitygw@v1.12.0` into a per-run temporary
`GOBIN` directory and prepends that directory to `PATH`. The integration suite
therefore uses the v1.12.0 binary rather than any binary already on `PATH`.
The Chainsaw bootstrap pins the matching `versity/versitygw:v1.12.0` image.

A multi-version CI matrix is not currently configured. If the suite tests more
versions, list each pin and run it separately. Do not use `latest` as a tested
version.
