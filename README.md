# VersityGW COSI Driver

[![CI](https://github.com/isac322/versitygw-cosi-driver/actions/workflows/ci.yaml/badge.svg)](https://github.com/isac322/versitygw-cosi-driver/actions/workflows/ci.yaml)
[![Go Reference](https://pkg.go.dev/badge/github.com/isac322/versitygw-cosi-driver.svg)](https://pkg.go.dev/github.com/isac322/versitygw-cosi-driver)
[![Go Report Card](https://goreportcard.com/badge/github.com/isac322/versitygw-cosi-driver)](https://goreportcard.com/report/github.com/isac322/versitygw-cosi-driver)
[![License](https://img.shields.io/github/license/isac322/versitygw-cosi-driver)](LICENSE)
[![Release](https://img.shields.io/github/v/release/isac322/versitygw-cosi-driver?filter=app-*)](https://github.com/isac322/versitygw-cosi-driver/releases)

[COSI](https://github.com/kubernetes-sigs/container-object-storage-interface) (Container Object Storage Interface) is the Kubernetes-native way to manage object storage. It defines custom resources (`BucketClaim`, `BucketAccess`) that let you create S3 buckets and provision scoped credentials through plain YAML, the same way you'd use a `PersistentVolumeClaim` for block storage.

This driver implements COSI for [VersityGW](https://github.com/versity/versitygw), an open-source S3-compatible gateway that can front POSIX filesystems, Ceph, and other backends. If you're running VersityGW and want to manage buckets and per-app credentials through Kubernetes CRs instead of scripts or Terraform, this is the glue.

> **Experimental:** This driver supports COSI `v1alpha2` only. Upstream has not released `v1alpha2`; the controller and sidecar use staging images built from commit [`07d69f3`](https://github.com/kubernetes-sigs/container-object-storage-interface/commit/07d69f32f25c36f3cc3b732212ae87b653231e59).

## What it does

A `BucketClaim` provisions a bucket or binds to an existing one. A `BucketAccess` provisions an IAM user with a scoped policy for one or more claimed buckets and writes the connection details and credentials to Kubernetes Secrets. Multiple apps can share a bucket without sharing credentials.

Deleting a `BucketAccess` revokes that user's credentials. To rotate credentials without interrupting access, [create a replacement `BucketAccess`](docs/credential-rotation.md) before deleting the old one. Deleting a claim for an empty bucket removes the bucket under the `Delete` policy or leaves it in place under `Retain`.

## Compatibility

| Component | Versions |
|-----------|----------|
| Kubernetes | 1.32+ for the [CEL format library](https://kubernetes.io/docs/reference/using-api/cel/#kubernetes-format-library); the E2E suite targets kind `v1.36.1` |
| COSI CRDs | `objectstorage.k8s.io/v1alpha2` from `07d69f3` |
| COSI controller | `gcr.io/k8s-staging-sig-storage/objectstorage-controller:v20261214-controllerv0.2.0-rc1-397-g07d69f3` |
| COSI sidecar | `gcr.io/k8s-staging-sig-storage/objectstorage-sidecar:v20261214-controllerv0.2.0-rc1-397-g07d69f3` |
| VersityGW | v1.12.0 is the integration test target; IAM and Admin API must be enabled |
| Helm | 3.x or later (for Helm installs) |

## Quick Start

You need a running VersityGW instance with IAM enabled (`--iam-dir`) and the Admin API enabled (`--admin-port`). The driver needs network access to both endpoints from inside the cluster.

### 1. Install the COSI CRDs and controller

Use a cluster without an existing COSI installation. These manifests contain the upstream CRDs and controller from `07d69f3`, with the controller image set to the matching staging build.

```bash
COSI_BOOTSTRAP=https://raw.githubusercontent.com/isac322/versitygw-cosi-driver/app-v0.8.0-rc.1/test/chainsaw/bootstrap

kubectl apply --server-side -f "$COSI_BOOTSTRAP/cosi-v1alpha2-07d69f3-crds.yaml"
kubectl wait --for=condition=Established --timeout=60s \
  crd/bucketaccessclasses.objectstorage.k8s.io \
  crd/bucketaccesses.objectstorage.k8s.io \
  crd/bucketclaims.objectstorage.k8s.io \
  crd/bucketclasses.objectstorage.k8s.io \
  crd/buckets.objectstorage.k8s.io

kubectl apply -f "$COSI_BOOTSTRAP/cosi-v1alpha2-07d69f3-controller.yaml"
kubectl rollout status deployment/container-object-storage-controller \
  -n container-object-storage-system --timeout=120s
```

### 2. Install the driver

In the namespace where you install the driver, provide a Secret with the VersityGW root credentials under `rootAccessKeyId` and `rootSecretAccessKey`. The examples use `default` and assume the VersityGW endpoints are `http://versitygw:7070` (S3) and `http://versitygw:7071` (Admin).

#### Helm

If the VersityGW Helm release is named `versitygw`, point the driver at the Secret created by that chart:

```bash
helm install versitygw-cosi-driver \
  oci://ghcr.io/isac322/charts/versitygw-cosi-driver \
  --version 0.6.0-rc.1 \
  --namespace default \
  --set driver.name=versitygw.cosi.dev \
  --set versitygw.credentials.secretName=versitygw-versitygw-credentials
```

If VersityGW uses a different credentials Secret, set `versitygw.credentials.secretName` to that name. To use the default name, create `versitygw-root-credentials` and omit the Secret name override. Set `versitygw.s3Endpoint` and `versitygw.adminEndpoint` if your endpoints differ from the defaults.

#### Kustomize

Provide the Secret `versitygw-root-credentials` in `default`. For example, create it from two files containing the credentials with no trailing newline:

```bash
kubectl create secret generic versitygw-root-credentials -n default \
  --from-file=rootAccessKeyId=/path/to/root-access-key \
  --from-file=rootSecretAccessKey=/path/to/root-secret-key

kubectl apply -n default -k 'https://github.com/isac322/versitygw-cosi-driver/deploy/kustomize/default?ref=app-v0.8.0-rc.1'
```

Use an overlay to change the endpoints or the Secret reference.

### 3. Create a bucket

Both installers create the following classes by default. To request different settings, create a class with a new name; class specs are immutable.

```yaml
apiVersion: objectstorage.k8s.io/v1alpha2
kind: BucketClass
metadata:
  name: versitygw
spec:
  driverName: versitygw.cosi.dev
  deletionPolicy: Delete
---
apiVersion: objectstorage.k8s.io/v1alpha2
kind: BucketAccessClass
metadata:
  name: versitygw
spec:
  driverName: versitygw.cosi.dev
  authenticationType: Key
  multiBucketAccess: MultipleBuckets
```

Apply this claim as `bucketclaim.yaml`:

```yaml
apiVersion: objectstorage.k8s.io/v1alpha2
kind: BucketClaim
metadata:
  name: my-bucket
  namespace: default
spec:
  bucketClassName: versitygw
  protocols: [S3]
```

```bash
kubectl apply -f bucketclaim.yaml
kubectl wait -n default --for=jsonpath='{.status.readyToUse}'=true \
  bucketclaim/my-bucket --timeout=60s
```

For dynamic provisioning, the Kubernetes `Bucket` name and the physical S3 bucket name are both `bc-<claimUID>`. `BucketClaim.status.boundBucketName` identifies the Kubernetes object; `Bucket.status.bucketID` identifies the S3 bucket.

#### BucketClass parameters

All parameters are optional strings under `spec.parameters`. Unknown keys are rejected, and the encoded map must fit in 4 KiB.

| Parameter | Accepted values |
|-----------|-----------------|
| `versioning` | `Enabled`. VersityGW's POSIX backend requires `--versioning-dir`. Omit the parameter to leave versioning unchanged. |
| `tag.<key>` | A bucket tag. The suffix after `tag.` is the literal key, including any dots. Set at most 50 tags. Keys must be 1–128 UTF-16 code units, and values 0–256. Use ASCII letters, digits, spaces, and `+ - = . _ : / @`. Keys must not start with `aws:` or `cosi:`, regardless of case. |
| `corsRules` | A JSON array of 1–100 rules, in evaluation order. Each rule requires non-empty `allowedOrigins` and `allowedMethods` arrays. Methods are `GET`, `PUT`, `POST`, `DELETE`, or `HEAD`. Optional fields are `allowedHeaders`, `exposeHeaders`, `id`, and a non-negative integer `maxAgeSeconds`. |

For example, a `BucketClass` can set:

```yaml
  parameters:
    versioning: Enabled
    tag.team.name: analytics
    tag.classified: ""
    corsRules: >-
      [{"allowedOrigins":["https://app.example.com"],"allowedMethods":["GET"]}]
```

The driver reads back requested settings before reporting a dynamically provisioned bucket ready. For a static import, the settings are assertions: the driver checks the existing versioning status, requested tag values, and ordered CORS rules without modifying the bucket. Additional tags do not prevent import.

### 4. Get credentials

Apply this access request as `bucketaccess.yaml`. The driver supports `Key` authentication only; it does not support COSI `ServiceAccount` authentication.

```yaml
apiVersion: objectstorage.k8s.io/v1alpha2
kind: BucketAccess
metadata:
  name: my-bucket-access
  namespace: default
spec:
  bucketAccessClassName: versitygw
  protocol: S3
  bucketClaims:
    - bucketClaimName: my-bucket
      accessSecretName: my-bucket-credentials
      accessModes:
        objectData: ReadWrite
```

```bash
kubectl apply -f bucketaccess.yaml
kubectl wait -n default --for=condition=Provisioned \
  bucketaccess/my-bucket-access --timeout=60s
```

Use `Provisioned=True` to check access readiness with this sidecar build. The sidecar writes these keys to `my-bucket-credentials`:

| Secret key | Value |
|------------|-------|
| `BUCKET_NAME` | S3 bucket name |
| `AWS_ENDPOINT_URL` | VersityGW S3 endpoint |
| `AWS_DEFAULT_REGION` | S3 region |
| `AWS_S3_ADDRESSING_STYLE` | `path` (default) or `virtual` |
| `AWS_ACCESS_KEY_ID` | Provisioned IAM user's access key ID |
| `AWS_SECRET_ACCESS_KEY` | Provisioned IAM user's secret access key |

Add this to the application container spec:

```yaml
envFrom:
  - secretRef:
      name: my-bucket-credentials
```

Configure the S3 client to use the advertised addressing style. For example, with the AWS CLI run `aws configure set default.s3.addressing_style "$AWS_S3_ADDRESSING_STYLE"`; the CLI does not apply the environment variable on its own.

To access multiple buckets with one grant, add one `bucketClaims` entry and a unique `accessSecretName` per claim. The Secrets share one key pair and carry different bucket names. Mount them separately instead of merging their environment variables.

### Access modes

Each `bucketClaims` entry must set at least one access mode. Modes are independent across categories and buckets. `ReadWrite` combines `ReadOnly` and `WriteOnly`; an omitted category grants no actions.

| Category | `ReadOnly` | `WriteOnly` |
|----------|------------|-------------|
| `objectData` | Read objects, versions, and incomplete uploads; list objects, versions, multipart uploads, and upload parts | Upload and delete objects or versions; abort multipart uploads |
| `objectMetadata` | Read tags, retention, and legal holds; read attributes when `objectData` also grants reads | Write or delete tags; set retention and legal holds |
| `bucketMetadata` | Read tags, versioning, CORS, object lock, ownership controls, ACL, and location | Set tags, versioning, CORS, and object lock |

The driver never grants bucket creation or deletion, bucket policy or ACL writes, or listing all buckets. Some S3 operations require permissions from more than one category. Use `spec.disallowedBucketAccessModes` on a `BucketAccessClass` to forbid specific modes by category.

#### BucketAccessClass parameters

Set `spec.parameters.objectPrefix` to restrict object permissions to a literal, case-sensitive directory such as `team-a/`. It must end in `/` and cannot start with `/` or contain `*`, `?`, `$`, `\`, `%`, empty segments, `.` segments, or `..` segments. The same prefix applies to every bucket in the grant.

Object and version listings must request a prefix within that directory (for example `Prefix=team-a/`). These grants do not allow bucket-wide multipart upload listings; operations on individual uploads remain scoped to the object prefix. Bucket metadata permissions still apply to the whole bucket.

## Configuration

### Helm Values

Key parameters are listed below. See [`values.yaml`](deploy/helm/versitygw-cosi-driver/values.yaml) for the full list, including `securityContext`, `serviceAccount`, `nodeSelector`, `tolerations`, and `affinity`.

| Parameter | Description | Default |
|-----------|-------------|---------|
| `driver.name` | COSI driver name (required) | `""` |
| `versitygw.s3Endpoint` | VersityGW S3 API endpoint used by the driver | derived from `serviceName` |
| `versitygw.s3AdvertisedEndpoint` | S3 endpoint written to workload Secrets | `versitygw.s3Endpoint` |
| `versitygw.s3AddressingStyle` | S3 addressing style advertised to workloads | `path` |
| `versitygw.adminEndpoint` | VersityGW Admin API endpoint | derived from `serviceName` |
| `versitygw.identityMode` | Grant identity backend: `legacy-admin` or `standalone-iam` | `legacy-admin` |
| `versitygw.iamEndpoint` | Public IAM Query endpoint; required in `standalone-iam` mode | `""` |
| `versitygw.iamCredentials.secretName` | Optional IAM credentials Secret; configure its keys with `accessKeyField` and `secretKeyField` | reuse `versitygw.credentials` |
| `driver.stateNamespace` | Existing namespace for driver grant Secrets | pod namespace |
| `versitygw.region` | S3 region | `us-east-1` |
| `versitygw.credentials.secretName` | Admin credentials Secret name | `versitygw-root-credentials` |
| `driver.image.repository` | Driver container image | `ghcr.io/isac322/versitygw-cosi-driver` |
| `driver.image.tag` | Image tag (defaults to chart appVersion) | `""` |
| `sidecar.extraArgs` | Extra arguments for COSI sidecar (e.g. `["--zap-log-level=debug"]`) | `[]` |
| `bucketClass.create` | Create a default BucketClass | `true` |
| `bucketAccessClass.create` | Create a default BucketAccessClass | `true` |
| `bucketAccessClass.multiBucketAccess` | Allow one claim (`SingleBucket`) or multiple claims (`MultipleBuckets`) per grant | `MultipleBuckets` |
| `bucketAccessClass.disallowedBucketAccessModes` | Lists of forbidden access modes by category | `{}` |

The advertised S3 settings, standalone IAM, and protected grant state require a driver image newer than `0.8.0-rc.1`.

Sidecar leader election is off by default. If you add `--leader-elect` to its arguments, grant its ServiceAccount access to Leases in the sidecar's namespace.

### Environment Variables

| Variable | Description |
|----------|-------------|
| `DRIVER_NAME` | COSI driver name (required) |
| `COSI_ENDPOINT` | Shared driver/sidecar Unix socket (default: `unix:///var/lib/cosi/cosi.sock`) |
| `VERSITYGW_S3_ENDPOINT` | VersityGW S3 API endpoint used by the driver |
| `VERSITYGW_S3_ADVERTISED_ENDPOINT` | S3 endpoint written to workload Secrets (defaults to `VERSITYGW_S3_ENDPOINT`) |
| `VERSITYGW_S3_ADDRESSING_STYLE` | Addressing style advertised to workloads: `path` (default) or `virtual` |
| `VERSITYGW_ADMIN_ENDPOINT` | VersityGW Admin API endpoint URL |
| `VERSITYGW_ADMIN_ACCESS` | Admin access key |
| `VERSITYGW_ADMIN_SECRET` | Admin secret key |
| `VERSITYGW_IDENTITY_MODE` | Grant identity backend (default: `legacy-admin`) |
| `VERSITYGW_IAM_ENDPOINT` | Public IAM Query endpoint; required in `standalone-iam` mode |
| `VERSITYGW_IAM_ACCESS` / `VERSITYGW_IAM_SECRET` | Optional IAM credentials pair; defaults to the configured Admin credentials |
| `DRIVER_STATE_NAMESPACE` | Namespace for driver grant Secrets; defaults to `POD_NAMESPACE` |
| `POD_NAMESPACE` | Pod namespace from the Kubernetes downward API |
| `VERSITYGW_REGION` | S3 region (default: `us-east-1`) |

Set the advertised endpoint to a name that workloads can resolve. For a Kubernetes Service accessed from other namespaces, use its fully qualified name, for example `http://versitygw.storage.svc.cluster.local:7070`. Adjust the suffix if your cluster uses a different DNS domain.

Virtual-hosted addressing requires an advertised DNS hostname without a path prefix and a gateway that serves `<bucket>.<hostname>`. Configure DNS and, for HTTPS, a certificate that covers those bucket hostnames. The driver's own S3 requests always use path-style addressing at `VERSITYGW_S3_ENDPOINT`. The advertised endpoint and region each have a 128-byte limit.

### Standalone IAM and Grant State

By default, the driver creates access keys through the VersityGW Admin API and grants access through bucket policies. If your S3 gateway uses the VersityGW standalone IAM service (v1.12.0 or later), set `versitygw.identityMode` to `standalone-iam` and `versitygw.iamEndpoint` to the service's public IAM Query endpoint. Do not point the driver at the private listener used by the S3 gateway. The driver creates users under `/versitygw-cosi-driver/` and rejects grants whose combined inline policy exceeds 2,048 bytes.

For Kustomize, patch `VERSITYGW_IDENTITY_MODE` and `VERSITYGW_IAM_ENDPOINT` in the driver container. To use separate IAM credentials, provide the optional `versitygw-iam-credentials` Secret with `rootAccessKeyId` and `rootSecretAccessKey`. If you set `DRIVER_STATE_NAMESPACE` to a different namespace, place the grant-state Role and RoleBinding there and keep the binding's subject in the driver's namespace.

Standalone IAM requires running in Kubernetes with permission to get, create, update, and delete Secrets in the state namespace. The driver stores IAM-issued credentials in its own Secrets so it can return the same key pair after a restart. Restrict access to these Secrets, enable encryption at rest, and keep a single driver replica. Do not delete the state Secrets independently of their grants.

Kubernetes deployments also use grant state in `legacy-admin` mode. In either mode, after an account's intent is recorded, reusing its ID with a different bucket set, access mode, or parameter fails with `AlreadyExists`. Create a new `BucketAccess` to change permissions. The legacy Admin API can still run outside Kubernetes without grant state.

### Verify Static Bucket Ownership

Set `Bucket.spec.parameters.expectedBucketOwner` to the VersityGW owner account ID when importing an existing bucket. The driver sends the assertion in `HeadBucket` and refuses to bind the claim if the gateway denies the owner check. This parameter is not allowed when creating a bucket.

## Architecture

```mermaid
graph LR
    Claim[BucketClaim] --> Controller[COSI controller]
    Access[BucketAccess] --> Controller
    Controller --> Resources[Bucket and BucketAccess]
    Resources --> Sidecar[COSI sidecar]
    Sidecar -- gRPC over Unix socket --> Driver[VersityGW COSI driver]
    Sidecar --> Secrets[Access Secrets]
    Driver -- S3 API --> VGW[VersityGW]
    Driver -- Admin API or IAM Query API --> VGW
```

The controller binds claims and resolves access requests. The sidecar watches the resulting `Bucket` and `BucketAccess` resources. It calls `DriverGetInfo` to discover the driver name and S3 support.

- For dynamic buckets, the sidecar stores the ID returned by `DriverGenerateBucketId`, then calls `DriverCreateBucket`. For a static bucket, it calls `DriverGetBucket` with the existing S3 bucket name. `DriverDeleteBucket` deletes an empty bucket when the deletion policy calls for it.
- For access, the sidecar stores the account ID returned by `DriverGenerateBucketAccessId`, then calls `DriverGrantBucketAccess` with the per-bucket modes. The driver creates a user through the VersityGW Admin API and updates each bucket policy through the S3 API. The sidecar writes the returned details to Secrets. `DriverRevokeBucketAccess` removes the user's policy entries and deletes the user.

The driver updates bucket policies with a read-modify-write operation. Run only one driver replica per managed VersityGW instance. The provided Deployments use `Recreate` so updates do not run two replicas at once.

## Migrating from v1alpha1

If you need to keep the previous COSI API, use app `0.7.x` and chart `0.5.x` from the [`release-0.7`](https://github.com/isac322/versitygw-cosi-driver/tree/release-0.7) branch. There is no in-place upgrade: the two API versions share CRD names and there is no conversion. Do not overwrite or delete the old CRDs as an upgrade step.

To keep the bucket data, re-import it into a separate cluster running the new stack:

1. Inventory the old claims and grants across namespaces, map each claim to its actual S3 bucket name, and verify backups of the data. Quiesce application writes before moving access.
2. On the old cluster, verify `spec.deletionPolicy: Retain` on each `Bucket` you plan to keep; changing the class does not update existing buckets. Revoke old `BucketAccess` grants while the old controller and driver are still running, and verify their credentials no longer work.
3. On the new cluster, apply a `Bucket` and `BucketClaim` like the example below. Set `existingBucketID` to the actual S3 bucket name and `existingBucketName` to the Kubernetes `Bucket` name. Do not copy old status, UIDs, finalizers, or credential Secrets.
4. Wait for the new claim to become ready, create new grants, and update applications to use the new Secrets. Verify that the applications can read the retained data before resuming writes and retiring the old stack.

```yaml
apiVersion: objectstorage.k8s.io/v1alpha2
kind: Bucket
metadata:
  name: imported-bucket
spec:
  driverName: versitygw.cosi.dev
  deletionPolicy: Retain
  existingBucketID: actual-s3-bucket-name
  protocols: [S3]
  bucketClaimRef:
    namespace: default
    name: imported-claim
---
apiVersion: objectstorage.k8s.io/v1alpha2
kind: BucketClaim
metadata:
  name: imported-claim
  namespace: default
spec:
  existingBucketName: imported-bucket
  protocols: [S3]
```

## How does this compare to other approaches?

**Terraform / Crossplane / ACK** can manage S3 buckets, but they're general-purpose tools with their own state management. COSI is purpose-built for object storage in Kubernetes and handles the full lifecycle (bucket + credentials + cleanup) through CRs that feel native.

**Other COSI drivers** exist for different storage backends:

| Project | Storage Backend |
|---------|----------------|
| [cosi-driver-sample](https://github.com/kubernetes-sigs/cosi-driver-sample) | None (reference implementation) |
| [Scality COSI driver](https://github.com/scality/cosi-driver) | Scality RING / ARTESCA |
| [Rook Ceph COSI](https://rook.io/docs/rook/latest/Storage-Configuration/Object-Storage-RGW/cosi/) | Ceph RGW |
| **versitygw-cosi-driver** | [VersityGW](https://github.com/versity/versitygw) |

## Troubleshooting

**BucketClaim stays pending:**
Check that the COSI controller is running (`kubectl get pods -A | grep objectstorage`), check driver logs (`kubectl logs deploy/versitygw-cosi-driver -c driver`), and make sure VersityGW is reachable from the cluster.

**"XAdminMethodNotSupported" error:**
VersityGW needs IAM enabled. Pass `--iam-dir` when starting VersityGW, or set `iam.enabled=true` in the VersityGW Helm chart.

**Access denied after granting:**
Check that the grant is `Provisioned=True` and that its access modes cover the operation. If the grant has not provisioned, check its conditions and the driver's admin credentials.

## Known issues

With COSI controller commit `07d69f3`, deleting a `BucketClaim` while a
`BucketAccess` still references it can leave the claim `Terminating` after
the access is gone. Once all referencing `BucketAccess` objects are gone,
add and remove the controller's access-reference annotation to requeue the
claim. Set `namespace` and `claim` to the affected claim's namespace and name:

```bash
kubectl annotate -n "$namespace" "bucketclaim/$claim" \
  objectstorage.k8s.io/has-bucketaccess-references= --overwrite &&
kubectl annotate -n "$namespace" "bucketclaim/$claim" \
  objectstorage.k8s.io/has-bucketaccess-references-
```

Leave the claim's finalizers in place.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for development setup, testing, and PR guidelines.

## Related Projects

- [VersityGW](https://github.com/versity/versitygw) - S3-compatible gateway for POSIX, Ceph, and other backends
- [COSI Specification](https://github.com/kubernetes-sigs/container-object-storage-interface/tree/07d69f32f25c36f3cc3b732212ae87b653231e59/proto) - Container Object Storage Interface spec (proto)
- [COSI Controller](https://github.com/kubernetes-sigs/container-object-storage-interface) - Reference COSI controller

## Adopters

Using versitygw-cosi-driver? [Open a PR](https://github.com/isac322/versitygw-cosi-driver/pulls) to add your organization here.

## License

[MIT](LICENSE)
