# versitygw-cosi-driver

![Version](https://img.shields.io/badge/dynamic/yaml?url=https%3A%2F%2Fraw.githubusercontent.com%2Fisac322%2Fversitygw-cosi-driver%2Fmaster%2Fdeploy%2Fhelm%2Fversitygw-cosi-driver%2FChart.yaml&query=%24.version&label=Chart&color=blue)
![AppVersion](https://img.shields.io/badge/dynamic/yaml?url=https%3A%2F%2Fraw.githubusercontent.com%2Fisac322%2Fversitygw-cosi-driver%2Fmaster%2Fdeploy%2Fhelm%2Fversitygw-cosi-driver%2FChart.yaml&query=%24.appVersion&label=App&color=green)

Helm chart for the [VersityGW COSI Driver](https://github.com/isac322/versitygw-cosi-driver). Deploys a [COSI](https://github.com/kubernetes-sigs/container-object-storage-interface) driver that manages S3 buckets and per-app credentials on [VersityGW](https://github.com/versity/versitygw) through Kubernetes custom resources (`BucketClaim`, `BucketAccess`).

See the [project README](https://github.com/isac322/versitygw-cosi-driver) for architecture, features, and troubleshooting.

## Prerequisites

- Kubernetes 1.32+ for the CEL format library
- Helm 3.x or later
- The [experimental COSI v1alpha2 CRDs and controller](https://github.com/isac322/versitygw-cosi-driver/blob/master/README.md#1-install-the-cosi-crds-and-controller), pinned to upstream commit `bd88432`
- A running [VersityGW](https://github.com/versity/versitygw) instance with IAM and Admin API enabled
- An admin credentials Secret in the target namespace

## Installing the Chart

This chart supports COSI v1alpha2 only. Do not upgrade a previous API installation in place; see the [migration guide](https://github.com/isac322/versitygw-cosi-driver/blob/master/README.md#migrating-from-v1alpha1).

Install the pinned CRDs and controller first. If your VersityGW Helm release is named `versitygw`, point the driver at the credentials Secret created by that chart:

```bash
helm install versitygw-cosi-driver \
  oci://ghcr.io/isac322/charts/versitygw-cosi-driver \
  --version 0.6.0-rc.1 \
  --set driver.name=versitygw.cosi.dev \
  --set driver.image.tag=0.8.0-rc.2 \
  --set sidecar.image.tag=v20261216-controllerv0.2.0-rc1-406-gbd88432 \
  --set versitygw.credentials.secretName=versitygw-versitygw-credentials
```

For a different Secret, set `versitygw.credentials.secretName` to its name. The default is `versitygw-root-credentials`, with keys `rootAccessKeyId` and `rootSecretAccessKey`.

Run one driver replica per managed VersityGW instance. The Deployment replaces the old Pod before starting a new one so their bucket policy updates cannot overlap.

Sidecar leader election is off by default. If you add `--leader-elect` to `sidecar.extraArgs`, grant its ServiceAccount access to Leases in the release namespace.

## Bucket Names

For dynamic provisioning, the Kubernetes `Bucket` and S3 bucket are both named `bc-<claimUID>`. Look up the Kubernetes object using `BucketClaim.status.boundBucketName` and the S3 name using `Bucket.status.bucketID`.

To use an existing S3 bucket, set `Bucket.spec.existingBucketID` to its S3 name, and set `BucketClaim.spec.existingBucketName` to the Kubernetes `Bucket` name. The [static import example](https://github.com/isac322/versitygw-cosi-driver/blob/master/README.md#migrating-from-v1alpha1) shows both resources.

## Uninstalling the Chart

Revoke any grants and clean up claims while the controller and driver are still running. Check each bucket's deletion policy before deleting its claim.

```bash
helm uninstall versitygw-cosi-driver
```

Uninstalling removes the chart-managed classes. It does not remove user-created COSI resources or clean up the corresponding buckets and users in VersityGW.

## Values

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `driver.name` | string | `""` | COSI driver name (**required**). Must be unique per driver instance. |
| `driver.image.repository` | string | `ghcr.io/isac322/versitygw-cosi-driver` | Driver container image |
| `driver.image.tag` | string | `""` | Image tag (defaults to chart appVersion) |
| `driver.image.pullPolicy` | string | `IfNotPresent` | Image pull policy |
| `driver.resources` | object | `{}` | Resource requests/limits for driver container |
| `driver.securityContext` | object | see `values.yaml` | Security context for driver container |
| `sidecar.image.repository` | string | `gcr.io/k8s-staging-sig-storage/objectstorage-sidecar` | COSI staging sidecar image |
| `sidecar.image.tag` | string | `v20261216-controllerv0.2.0-rc1-406-gbd88432` | Sidecar image tag |
| `sidecar.extraArgs` | list | `[]` | Extra sidecar arguments (e.g. `["--zap-log-level=debug"]`) |
| `sidecar.resources` | object | `{}` | Resource requests/limits for sidecar container |
| `sidecar.securityContext` | object | see `values.yaml` | Security context for sidecar container |
| `versitygw.serviceName` | string | `versitygw` | VersityGW service name for endpoint derivation |
| `versitygw.s3Endpoint` | string | `""` | S3 API endpoint (derived from serviceName if empty) |
| `versitygw.s3AdvertisedEndpoint` | string | `""` | S3 endpoint written to workload Secrets (uses the S3 API endpoint if empty) |
| `versitygw.s3AddressingStyle` | string | `path` | S3 addressing style written to workload Secrets (`path` or `virtual`) |
| `versitygw.s3Port` | int | `7070` | S3 API port (used when s3Endpoint is empty) |
| `versitygw.adminEndpoint` | string | `""` | Admin API endpoint (derived from serviceName if empty) |
| `versitygw.adminPort` | int | `7071` | Admin API port (used when adminEndpoint is empty) |
| `versitygw.region` | string | `us-east-1` | S3 region |
| `versitygw.credentials.secretName` | string | `versitygw-root-credentials` | Admin credentials Secret name |
| `versitygw.credentials.accessKeyField` | string | `rootAccessKeyId` | Access key field name in Secret |
| `versitygw.credentials.secretKeyField` | string | `rootSecretAccessKey` | Secret key field name in Secret |
| `serviceAccount.create` | bool | `true` | Create a ServiceAccount |
| `serviceAccount.name` | string | `""` | ServiceAccount name (generated if empty) |
| `serviceAccount.annotations` | object | `{}` | ServiceAccount annotations |
| `rbac.create` | bool | `true` | Create ClusterRole and ClusterRoleBinding |
| `bucketClass.create` | bool | `true` | Create a default BucketClass |
| `bucketClass.name` | string | `""` | BucketClass name (defaults to `versitygw`) |
| `bucketClass.deletionPolicy` | string | `Delete` | Bucket deletion policy |
| `bucketAccessClass.create` | bool | `true` | Create a default BucketAccessClass |
| `bucketAccessClass.name` | string | `""` | BucketAccessClass name (defaults to `versitygw`) |
| `bucketAccessClass.authenticationType` | string | `Key` | Authentication type. Only `Key` is supported. |
| `bucketAccessClass.multiBucketAccess` | string | `MultipleBuckets` | Set `SingleBucket` to allow one claim per grant. |
| `bucketAccessClass.disallowedBucketAccessModes` | object | `{}` | Lists of forbidden modes by category: `objectData`, `objectMetadata`, or `bucketMetadata`. |
| `podSecurityContext` | object | see `values.yaml` | Pod-level security context |
| `nodeSelector` | object | `{}` | Node selector |
| `tolerations` | list | `[]` | Tolerations |
| `affinity` | object | `{}` | Affinity rules |
| `podAnnotations` | object | `{}` | Pod annotations |
| `podLabels` | object | `{}` | Pod labels |
| `imagePullSecrets` | list | `[]` | Image pull secrets |
