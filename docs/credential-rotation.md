# Rotate S3 credentials

Create a replacement `BucketAccess` before revoking the old one. Both grants can access the same buckets during the rollout.

1. Copy the existing `BucketAccess` spec into a new manifest in the same namespace. Keep the class, protocol, claims, and access modes. Give the new `BucketAccess` a different `metadata.name` and use a new `accessSecretName` for every claim.
2. Apply the manifest and wait for the new grant:

   ```sh
   kubectl apply -f replacement-bucketaccess.yaml
   kubectl wait -n <namespace> --for=condition=Provisioned bucketaccess/<replacement> --timeout=60s
   ```

3. From the workload namespace, use each Secret separately to run an S3 operation the grant permits. Verify that both the old and new credentials work. Do not print either Secret.
4. Update the workload to reference the new Secret names and roll out the change. Verify the new Pods can access the buckets before moving on. If the rollout fails, return the workload to the old Secrets and fix the rollout before revoking anything.
5. Delete the old `BucketAccess` and wait for Kubernetes to remove it. Do not delete the bucket claims. In the same test context used in step 3, repeat the previously successful operation with the old key and confirm S3 rejects it. Verify that the same operation still works with the new key.
