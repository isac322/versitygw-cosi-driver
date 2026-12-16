# Rotate S3 credentials with a replacement BucketAccess

A v1alpha1 `BucketAccess` identifies a gateway account. Retrying an existing
`BucketAccess` returns the same credentials. To rotate them, create a second
`BucketAccess` for the same claim and give it a new credentials Secret. Both
accounts can access the bucket while you roll out the new Secret.

1. Create a replacement in the same namespace as the original. Use the same
   `bucketClaimName` and the desired `bucketAccessClassName`; change both the
   resource name and `credentialsSecretName`.

   ```yaml
   apiVersion: objectstorage.k8s.io/v1alpha1
   kind: BucketAccess
   metadata:
     name: my-bucket-access-2026-12
     namespace: default
   spec:
     bucketClaimName: my-bucket
     bucketAccessClassName: versitygw
     credentialsSecretName: my-bucket-credentials-2026-12
     protocol: s3
   ```

2. Wait for the new Secret, then update the workload to reference it. Restart
   or roll out workloads that read credentials only at startup. Verify the
   new credentials with an S3 operation the workload needs.
3. After all consumers have switched, delete the old `BucketAccess` (not
   the `BucketClaim`). The driver revokes the old gateway credentials. Verify
   that requests signed with the old credentials fail and that the workload
   still works with the new Secret.

If the rollout fails before revocation, switch the workload back to the old
Secret. Once the old `BucketAccess` has been revoked, do not reuse its Secret;
create another replacement if needed. Deleting only a Secret does not revoke
the corresponding gateway account.
