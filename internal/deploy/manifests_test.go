package deploy

import (
	"bytes"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

const (
	helmChart    = "../../deploy/helm/versitygw-cosi-driver"
	driverName   = "versitygw.cosi.dev"
	cosiVersion  = "objectstorage.k8s.io/v1alpha2"
	sidecarImage = "gcr.io/k8s-staging-sig-storage/objectstorage-sidecar:" +
		"v20261214-controllerv0.2.0-rc1-397-g07d69f3"
)

func TestDeploymentManifests(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name               string
		tool               string
		args               []string
		deletionPolicy     string
		multiBucket        string
		disallowedModes    map[string]any
		sidecarArgs        []string
		driverImage        string
		advertisedEndpoint string
		addressingStyle    string
	}{
		{
			name:            "Helm defaults",
			addressingStyle: "path",
			tool:            "helm",
			args:            []string{"template", "driver", helmChart, "--set", "driver.name=" + driverName},
			deletionPolicy:  "Delete",
			multiBucket:     "MultipleBuckets",
			driverImage:     "ghcr.io/isac322/versitygw-cosi-driver:0.8.0-rc.1",
		},
		{
			name: "Helm overrides",
			tool: "helm",
			args: []string{
				"template", "driver", helmChart,
				"--set", "driver.name=" + driverName,
				"--set", "bucketClass.deletionPolicy=Retain",
				"--set", "bucketAccessClass.multiBucketAccess=SingleBucket",
				"--set-json", `bucketAccessClass.disallowedBucketAccessModes={"objectData":["WriteOnly"],"objectMetadata":["ReadWrite"],"bucketMetadata":["ReadOnly"]}`,
				"--set", "sidecar.extraArgs={--zap-log-level=debug}",
				"--set", "versitygw.s3AdvertisedEndpoint=https://objects.example.com",
				"--set", "versitygw.s3AddressingStyle=virtual",
			},
			deletionPolicy: "Retain",
			multiBucket:    "SingleBucket",
			disallowedModes: map[string]any{
				"objectData":     []any{"WriteOnly"},
				"objectMetadata": []any{"ReadWrite"},
				"bucketMetadata": []any{"ReadOnly"},
			},
			sidecarArgs:        []string{"--zap-log-level=debug"},
			advertisedEndpoint: "https://objects.example.com",
			addressingStyle:    "virtual",
		},
		{
			name:           "Kustomize defaults",
			tool:           "kubectl",
			args:           []string{"kustomize", "../../deploy/kustomize/default"},
			deletionPolicy: "Delete",
			multiBucket:    "MultipleBuckets",
			driverImage:    "ghcr.io/isac322/versitygw-cosi-driver:0.8.0-rc.1",
		},
	}

	for i := range tests {
		tt := &tests[i]
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			manifests := renderManifests(t, tt.tool, tt.args...)
			assertClass(t, manifests["BucketClass"], map[string]any{
				"driverName":     driverName,
				"deletionPolicy": tt.deletionPolicy,
			})

			accessClass := map[string]any{
				"driverName":         driverName,
				"authenticationType": "Key",
				"multiBucketAccess":  tt.multiBucket,
			}
			if tt.disallowedModes != nil {
				accessClass["disallowedBucketAccessModes"] = tt.disallowedModes
			}

			assertClass(t, manifests["BucketAccessClass"], accessClass)
			assertDeployment(t, manifests["Deployment"], tt.sidecarArgs, tt.driverImage, tt.advertisedEndpoint, tt.addressingStyle)
			assertSidecarRules(t, manifests["ClusterRole"])
		})
	}
}

func TestHelmRejectsInvalidAccessClasses(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		field string
		value string
	}{
		{"authenticationType", `"ServiceAccount"`},
		{"multiBucketAccess", `"Unlimited"`},
		{"disallowedBucketAccessModes.objectData", `["Any"]`},
		{"disallowedBucketAccessModes.objectMetadata", `[]`},
		{"disallowedBucketAccessModes.bucketMetadata", `["ReadOnly","ReadOnly"]`},
	} {
		t.Run(tt.field, func(t *testing.T) {
			t.Parallel()

			field := "bucketAccessClass." + tt.field
			cmd := manifestCommand(t, "helm", "template", "driver", helmChart,
				"--set", "driver.name="+driverName, "--set-json", field+"="+tt.value)
			output, err := cmd.CombinedOutput()
			require.Error(t, err)
			require.Contains(t, string(output), "schema")
			require.Contains(t, strings.ReplaceAll(string(output), "/", "."), field)
		})
	}
}

type manifest struct {
	Kind       string
	APIVersion string `yaml:"apiVersion"`
	Spec       yaml.Node
	Rules      []map[string][]string
	Other      map[string]any `yaml:",inline"`
}

func manifestCommand(t *testing.T, tool string, args ...string) *exec.Cmd {
	t.Helper()

	path, err := exec.LookPath(tool)
	require.NoError(t, err, "install %s to run the deployment manifest tests", tool)

	return exec.CommandContext(t.Context(), path, args...)
}

func renderManifests(t *testing.T, tool string, args ...string) map[string]*manifest {
	t.Helper()

	cmd := manifestCommand(t, tool, args...)

	var stderr bytes.Buffer

	cmd.Stderr = &stderr
	output, err := cmd.Output()
	require.NoError(t, err, "%s %v: %s", tool, args, stderr.String())

	dec := yaml.NewDecoder(bytes.NewReader(output))
	manifests := make(map[string]*manifest)

	for {
		doc := new(manifest)
		err := dec.Decode(doc)
		if errors.Is(err, io.EOF) {
			return manifests
		}

		require.NoError(t, err)

		switch doc.Kind {
		case "BucketClass", "BucketAccessClass", "Deployment", "ClusterRole":
			require.NotContains(t, manifests, doc.Kind, "duplicate rendered resource kind")
			manifests[doc.Kind] = doc
		}
	}
}

func assertClass(t *testing.T, doc *manifest, want map[string]any) {
	t.Helper()

	require.NotNil(t, doc, "missing rendered COSI class")
	require.Equal(t, cosiVersion, doc.APIVersion)

	var spec map[string]any

	require.NoError(t, doc.Spec.Decode(&spec))
	require.Equal(t, want, spec)

	for _, field := range []string{"driverName", "deletionPolicy", "authenticationType", "multiBucketAccess", "disallowedBucketAccessModes", "parameters"} {
		require.NotContains(t, doc.Other, field, "%s field %s belongs under spec", doc.Kind, field)
	}
}

func assertDeployment(t *testing.T, doc *manifest, sidecarArgs []string, driverImage, endpoint, style string) {
	t.Helper()

	type container struct {
		Name         string
		Image        string
		Args         []string
		Env          []struct{ Name, Value string }
		VolumeMounts []map[string]any `yaml:"volumeMounts"`
	}

	var spec struct {
		Replicas int
		Strategy struct{ Type string }
		Template struct {
			Spec struct{ Containers []container }
		}
	}

	require.NotNil(t, doc, "missing rendered Deployment")
	require.NoError(t, doc.Spec.Decode(&spec))
	require.Equal(t, 1, spec.Replicas)
	require.Equal(t, "Recreate", spec.Strategy.Type)

	containers := make(map[string]container, len(spec.Template.Spec.Containers))
	for _, c := range spec.Template.Spec.Containers {
		containers[c.Name] = c
	}

	sidecar := containers["sidecar"]
	require.Equal(t, sidecarImage, sidecar.Image)
	require.Equal(t, sidecarArgs, sidecar.Args)

	driver := containers["driver"]
	if driverImage != "" {
		require.Equal(t, driverImage, driver.Image)
	}

	require.Empty(t, driver.Args, "driver arguments must not override the shared socket endpoint")
	envValues := func(c container) map[string]string {
		values := make(map[string]string, len(c.Env))
		for _, env := range c.Env {
			values[env.Name] = env.Value
		}
		return values
	}
	driverEnv := envValues(driver)
	const socketEndpoint = "unix:///var/lib/cosi/cosi.sock"
	require.Equal(t, socketEndpoint, driverEnv["COSI_ENDPOINT"])
	require.Equal(t, socketEndpoint, envValues(sidecar)["COSI_ENDPOINT"])
	require.Equal(t, "http://versitygw:7070", driverEnv["VERSITYGW_S3_ENDPOINT"])
	if style != "" {
		require.Contains(t, driverEnv, "VERSITYGW_S3_ADVERTISED_ENDPOINT")
		require.Equal(t, endpoint, driverEnv["VERSITYGW_S3_ADVERTISED_ENDPOINT"])
		require.Equal(t, style, driverEnv["VERSITYGW_S3_ADDRESSING_STYLE"])
	}

	mount := map[string]any{"name": "socket-dir", "mountPath": "/var/lib/cosi"}
	require.Contains(t, driver.VolumeMounts, mount)
	require.Contains(t, sidecar.VolumeMounts, mount)
}

func assertSidecarRules(t *testing.T, doc *manifest) {
	t.Helper()

	require.NotNil(t, doc, "missing rendered ClusterRole")
	require.ElementsMatch(t, []map[string][]string{
		{
			"apiGroups": {"objectstorage.k8s.io"},
			"resources": {"buckets", "bucketaccesses"},
			"verbs":     {"get", "list", "watch", "update", "patch"},
		},
		{
			"apiGroups": {"objectstorage.k8s.io"},
			"resources": {"buckets/status", "bucketaccesses/status"},
			"verbs":     {"get", "update", "patch"},
		},
		{
			"apiGroups": {"objectstorage.k8s.io"},
			"resources": {"buckets/finalizers", "bucketaccesses/finalizers"},
			"verbs":     {"update"},
		},
		{
			"apiGroups": {""},
			"resources": {"secrets"},
			"verbs":     {"get", "list", "watch", "create", "update", "delete"},
		},
	}, doc.Rules)
}
