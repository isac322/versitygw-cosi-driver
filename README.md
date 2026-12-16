# VersityGW COSI Driver

[![CI](https://github.com/isac322/versitygw-cosi-driver/actions/workflows/ci.yaml/badge.svg)](https://github.com/isac322/versitygw-cosi-driver/actions/workflows/ci.yaml)
[![Go Reference](https://pkg.go.dev/badge/github.com/isac322/versitygw-cosi-driver.svg)](https://pkg.go.dev/github.com/isac322/versitygw-cosi-driver)
[![Go Report Card](https://goreportcard.com/badge/github.com/isac322/versitygw-cosi-driver)](https://goreportcard.com/report/github.com/isac322/versitygw-cosi-driver)
[![License](https://img.shields.io/github/license/isac322/versitygw-cosi-driver)](LICENSE)
[![Release](https://img.shields.io/github/v/release/isac322/versitygw-cosi-driver?filter=app-*)](https://github.com/isac322/versitygw-cosi-driver/releases)

[COSI](https://github.com/kubernetes-sigs/container-object-storage-interface) (Container Object Storage Interface) is the Kubernetes-native way to manage object storage. It defines custom resources (`BucketClaim`, `BucketAccess`) that let you create S3 buckets and provision scoped credentials through plain YAML, the same way you'd use a `PersistentVolumeClaim` for block storage.

This driver implements COSI for [VersityGW](https://github.com/versity/versitygw), an open-source S3-compatible gateway that can front POSIX filesystems, Ceph, and other backends. If you're running VersityGW and want to manage buckets and per-app credentials through Kubernetes CRs instead of scripts or Terraform, this is the glue.

> **Status**: Alpha. Works and is tested, but COSI itself is at `v1alpha1`. Expect breaking changes between minor versions.

## What it does

Apply a `BucketClaim` CR, and the driver creates the bucket on VersityGW. Apply a `BucketAccess` CR, and it creates a dedicated IAM user with a scoped bucket policy, then drops the credentials into a Secret. Delete the CRs, and everything gets cleaned up.

Multiple apps can share a bucket with independent access. Revoking one app's access doesn't affect others.

The driver talks to VersityGW over two APIs: the standard S3 API for bucket operations, and the VersityGW Admin API for user and policy management.

## Compatibility

| Component | Versions |
|-----------|----------|
| Kubernetes | 1.25+ (COSI requires 1.25) |
| COSI Controller | v0.2.x |
| VersityGW | 1.0.8+ (IAM and Admin API must be enabled; integration-tested against 1.12.x) |
| Helm | 3.x |

## Quick Start

You need a running VersityGW instance with IAM enabled (`--iam-dir`) and the Admin API enabled (`--admin-port`). The driver needs network access to both endpoints from inside the cluster.

### 1. Install the COSI Controller

```bash
kubectl create -k 'https://github.com/kubernetes-sigs/container-object-storage-interface//?ref=v0.2.2'
```

### 2. Install the Driver

The driver needs access to VersityGW's root credentials. If you installed VersityGW with its Helm chart (e.g. release name `versitygw`), it already created a Secret named `versitygw-versitygw-credentials` containing `rootAccessKeyId` and `rootSecretAccessKey`. Just point the driver at it:

#### Helm (VersityGW installed via Helm)

```bash
helm install versitygw-cosi-driver \
  oci://ghcr.io/isac322/charts/versitygw-cosi-driver \
  --set driver.name=versitygw.cosi.dev \
  --set versitygw.credentials.secretName=versitygw-versitygw-credentials
```

If you're running VersityGW outside of Helm, create the Secret manually first:

```bash
kubectl create secret generic versitygw-root-credentials \
  --from-literal=rootAccessKeyId=YOUR_ACCESS_KEY \
  --from-literal=rootSecretAccessKey=YOUR_SECRET_KEY

helm install versitygw-cosi-driver \
  oci://ghcr.io/isac322/charts/versitygw-cosi-driver \
  --set driver.name=versitygw.cosi.dev \
  --set versitygw.credentials.secretName=versitygw-root-credentials
```

#### Kustomize

```bash
kubectl apply -k 'https://github.com/isac322/versitygw-cosi-driver/deploy/kustomize/default/?ref=app-v0.5.0'
```

### 4. Create a Bucket

```yaml
apiVersion: objectstorage.k8s.io/v1alpha1
kind: BucketClaim
metadata:
  name: my-bucket
  namespace: default
spec:
  bucketClassName: versitygw
  protocols:
    - s3
```

```bash
$ kubectl get bucketclaim my-bucket
NAME        BUCKET CLASS   BUCKET READY   AGE
my-bucket   versitygw      true           30s
```

### 5. Get Credentials

```yaml
apiVersion: objectstorage.k8s.io/v1alpha1
kind: BucketAccess
metadata:
  name: my-bucket-access
  namespace: default
spec:
  bucketClaimName: my-bucket
  bucketAccessClassName: versitygw
  credentialsSecretName: my-bucket-credentials
  protocol: s3
```

This creates a VersityGW account named after the BucketAccess (`ba-<BucketAccess UID>`), adds it to the bucket policy, and writes the credentials to a Secret:

```bash
$ kubectl get secret my-bucket-credentials -o jsonpath='{.data}' | jq 'map_values(@base64d)'
{
  "accessKeyID": "ba-6f1c2d3e-4b5a-4c7d-8e9f-0a1b2c3d4e5f",
  "accessSecretKey": "...",
  "endpoint": "http://versitygw:7070",
  "region": "us-east-1"
}
```

Your app can mount this Secret and talk to VersityGW directly.

## Configuration

### Helm Values

Key parameters are listed below. See [`values.yaml`](deploy/helm/versitygw-cosi-driver/values.yaml) for the full list, including `securityContext`, `serviceAccount`, `nodeSelector`, `tolerations`, and `affinity`.

| Parameter | Description | Default |
|-----------|-------------|---------|
| `driver.name` | COSI driver name (required) | `""` |
| `versitygw.s3Endpoint` | VersityGW S3 API endpoint | derived from `serviceName` |
| `versitygw.s3AdvertisedEndpoint` | S3 endpoint returned to bucket consumers | effective `s3Endpoint` |
| `versitygw.adminEndpoint` | VersityGW Admin API endpoint | derived from `serviceName` |
| `versitygw.region` | S3 region | `us-east-1` |
| `versitygw.credentials.secretName` | Admin credentials Secret name | `versitygw-root-credentials` |
| `driver.image.repository` | Driver container image | `ghcr.io/isac322/versitygw-cosi-driver` |
| `driver.image.tag` | Image tag (defaults to chart appVersion) | `""` |
| `sidecar.extraArgs` | Extra arguments for COSI sidecar (e.g. `["--v=5"]`) | `[]` |
| `bucketClass.create` | Create a default BucketClass | `true` |
| `bucketAccessClass.create` | Create a default BucketAccessClass | `true` |

### Environment Variables

| Variable | Description |
|----------|-------------|
| `COSI_ENDPOINT` | Unix socket path; overridden by `--endpoint` (default: `/var/lib/cosi/cosi.sock`) |
| `DRIVER_NAME` | COSI driver name (required) |
| `VERSITYGW_S3_ENDPOINT` | VersityGW S3 API endpoint URL used by the driver |
| `VERSITYGW_S3_ADVERTISED_ENDPOINT` | S3 endpoint written to credentials; overridden by `--versitygw-s3-advertised-endpoint` (defaults to `VERSITYGW_S3_ENDPOINT`) |
| `VERSITYGW_ADMIN_ENDPOINT` | VersityGW Admin API endpoint URL |
| `VERSITYGW_ADMIN_ACCESS` | Admin access key |
| `VERSITYGW_ADMIN_SECRET` | Admin secret key |
| `VERSITYGW_REGION` | S3 region (default: `us-east-1`) |

### Endpoint for bucket consumers

The driver uses `VERSITYGW_S3_ENDPOINT` for management requests. Bucket
consumers use the `endpoint` in their credentials Secret. If workloads are in
a different namespace from VersityGW, a short Service name such as
`versitygw` may not resolve. Set `versitygw.s3AdvertisedEndpoint` to a qualified
Service URL such as `http://versitygw.storage.svc.cluster.local:7070` (replace
`storage` and `cluster.local` with your namespace and cluster domain), or a
URL reachable from the workloads. If the driver is also in a different
namespace, configure its S3 and Admin endpoints with qualified Service names
as well. Gateway URLs accept only HTTP or HTTPS and cannot include userinfo,
queries, or fragments.

### Bucket configuration

Set these optional `parameters` in a `BucketClass` (Helm:
`bucketClass.parameters`). The driver applies them when provisioning a new
bucket and checks that VersityGW stored them before reporting success.

| Parameter | Accepted value |
|-----------|----------------|
| `versioning` | `Enabled` only. On POSIX, configure VersityGW with `--versioning-dir`. Omit to leave versioning unchanged. |
| `tag.<key>` | One literal tag key per parameter, including any dots in the key. Up to 50 tags; keys are 1–128 UTF-16 code units and values are 0–256. Keys and values accept ASCII letters, digits, spaces, and `+-=._:/@`. Key prefixes `aws:` and `cosi:` are reserved, regardless of case. |
| `corsRules` | A JSON array of 1 to 100 rules, at most 4 KiB. The driver preserves rule order. |

Each CORS rule requires non-empty `allowedOrigins` and `allowedMethods`
arrays. Methods must be `GET`, `PUT`, `POST`, `DELETE`, or `HEAD`. A rule can
also specify `id`, non-empty `allowedHeaders` and `exposeHeaders` arrays, and
a non-negative integer `maxAgeSeconds`.

```yaml
parameters:
  versioning: Enabled
  tag.team.name: platform
  tag.billing: ""
  corsRules: '[{"allowedOrigins":["https://app.example.com"],"allowedMethods":["GET"]}]'
```

On retries, the driver preserves existing tags whose keys are not in the class.
The merged tag set must fit within the 50-tag limit.

If the gateway does not support or persist a requested setting, provisioning
fails with `FailedPrecondition`. The bucket may already exist; COSI can retry
after you fix the gateway configuration.

### Bucket access permissions

The default v1alpha1 `full` grant gives the account `s3:*` on the bucket and
its objects. Use it only for workloads you trust to manage the bucket,
including changing its policy or deleting the bucket. To limit the driver's
grant to object data operations, set `parameters.accessMode` in the
`BucketAccessClass` (Helm: `bucketAccessClass.parameters.accessMode`):

| Mode | Permissions granted by the driver |
|------|-----------------------------------|
| `full` (default) | All S3 actions on the bucket and its objects. |
| `read-only` | Get objects and object versions, list objects and versions, and get the bucket location. |
| `write-only` | Put and delete objects, abort multipart uploads, and list multipart uploads and their parts. |
| `read-write` | Both scoped presets above. |

The scoped presets do not grant bucket deletion or changes to bucket policies
or ACLs. They do not override access granted by other policy statements or
ACLs. To change an existing workload's permissions or rotate its credentials,
use a [replacement BucketAccess](docs/credential-rotation.md).

Set `parameters.objectPrefix` (Helm: `bucketAccessClass.parameters.objectPrefix`)
to grant access under a literal directory, such as `team-a/reports/`. It
requires an explicit `accessMode` of `read-only`, `write-only`, or `read-write`.
The prefix is case-sensitive, must end in `/`, and cannot start with `/` or
contain `*`, `?`, `$`, `\`, `%`, `//`, or `.` or `..` path segments.

Object requests are limited to that prefix. For read-capable grants, list
objects or versions with the exact prefix or a deeper one, such as
`Prefix=team-a/reports/`. Bucket-wide multipart upload listing is unavailable
with a prefix, but permitted multipart operations on individual keys still work.

## Architecture

```mermaid
graph LR
    BC[BucketClaim] --> CC[COSI Controller]
    BA[BucketAccess] --> CC
    CC --> CS[COSI Sidecar]
    CS -- gRPC / Unix Socket --> D[versitygw-cosi-driver]
    D -- S3 API --> VGW[VersityGW]
    D -- Admin API --> VGW
```

The driver runs as a Deployment with two containers: the driver itself (implements the COSI gRPC `Provisioner` and `Identity` services) and the standard [objectstorage-sidecar](https://github.com/kubernetes-sigs/container-object-storage-interface) that bridges Kubernetes CRs to gRPC calls. They communicate over a shared Unix socket.

When you create a `BucketClaim`, the COSI controller dispatches to the sidecar, which calls `DriverCreateBucket` on the driver. The driver validates the name and creates the bucket on VersityGW via S3 API.

When you create a `BucketAccess`, the same path calls `DriverGrantBucketAccess`. The driver creates an IAM user via the Admin API, attaches a bucket policy granting that user access, and returns the credentials to Kubernetes.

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
Make sure the admin credentials Secret exists with valid keys, and that the admin account has permission to create users and set bucket policies.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for development setup, testing, and PR guidelines.

## Related Projects

- [VersityGW](https://github.com/versity/versitygw) - S3-compatible gateway for POSIX, Ceph, and other backends
- [COSI Specification](https://github.com/kubernetes-sigs/container-object-storage-interface/tree/master/proto) - Container Object Storage Interface spec (proto)
- [COSI Controller](https://github.com/kubernetes-sigs/container-object-storage-interface) - Reference COSI controller

## Adopters

Using versitygw-cosi-driver? [Open a PR](https://github.com/isac322/versitygw-cosi-driver/pulls) to add your organization here.

## License

[MIT](LICENSE)
