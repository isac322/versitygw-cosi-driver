// Package testutil provides helpers for integration tests.
package testutil

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/stretchr/testify/require"
	"github.com/versity/versitygw/auth"

	"github.com/isac322/versitygw-cosi-driver/internal/config"
	"github.com/isac322/versitygw-cosi-driver/internal/versitygw"
)

// VersityGWInstance represents a running versitygw process for testing.
type VersityGWInstance struct {
	Endpoint      string // S3 API endpoint (http://127.0.0.1:<port>)
	AdminEndpoint string // Admin API endpoint (http://127.0.0.1:<port>)
	AccessKey     string
	SecretKey     string
	DataDir       string
}

// StartVersityGW launches an isolated versitygw instance for testing.
// Each call creates a unique temp directory, random ports, and unique credentials.
// The process and temp dir are automatically cleaned up via t.Cleanup().
func StartVersityGW(t *testing.T, posixArgs ...string) *VersityGWInstance {
	t.Helper()

	versitygwBin, err := exec.LookPath("versitygw")
	if err != nil {
		t.Skip("versitygw binary not found in PATH; skipping integration test")
	}

	dataDir := t.TempDir()
	s3Port := getFreePort(t)
	adminPort := getFreePort(t)
	accessKey := fmt.Sprintf("admin-%d", s3Port)
	secretKey := fmt.Sprintf("secret-%d", s3Port)

	// Global options precede the subcommand; POSIX options precede the data directory.
	args := make([]string, 0, 12+len(posixArgs))
	args = append(args,
		"--access", accessKey,
		"--secret", secretKey,
		"--port", fmt.Sprintf(":%d", s3Port),
		"--admin-port", fmt.Sprintf(":%d", adminPort),
		"--iam-dir", dataDir,
		"posix",
	)
	args = append(args, posixArgs...)
	args = append(args, dataDir)
	cmd := exec.Command(versitygwBin, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Start(); err != nil {
		t.Fatalf("failed to start versitygw: %v", err)
	}

	inst := &VersityGWInstance{
		Endpoint:      fmt.Sprintf("http://127.0.0.1:%d", s3Port),
		AdminEndpoint: fmt.Sprintf("http://127.0.0.1:%d", adminPort),
		AccessKey:     accessKey,
		SecretKey:     secretKey,
		DataDir:       dataDir,
	}

	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})

	waitForReady(t, inst)

	return inst
}

// S3Client returns a path-style S3 client signed as the root account.
func (inst *VersityGWInstance) S3Client() *s3.Client {
	return inst.S3ClientForCredentials(inst.AccessKey, inst.SecretKey)
}

// S3ClientForCredentials returns a path-style S3 client signed with the given keys.
func (inst *VersityGWInstance) S3ClientForCredentials(accessKey, secretKey string) *s3.Client {
	return s3.New(s3.Options{
		BaseEndpoint: aws.String(inst.Endpoint),
		Credentials:  credentials.NewStaticCredentialsProvider(accessKey, secretKey, ""),
		Region:       config.DefaultRegion,
		UsePathStyle: true,
	})
}

// CreateUser seeds an account through the Admin API, independently of the driver RPCs.
func (inst *VersityGWInstance) CreateUser(t *testing.T, accessKey, secretKey string, role auth.Role) {
	t.Helper()

	client := versitygw.NewClient(inst.Endpoint, inst.AdminEndpoint, inst.AccessKey, inst.SecretKey)
	require.NoError(t, client.CreateUser(t.Context(), accessKey, secretKey, role))
}

// CreateBucketAsUserPlus creates a non-root user and a bucket it owns.
func (inst *VersityGWInstance) CreateBucketAsUserPlus(t *testing.T, bucket, accessKey, secretKey string) *s3.Client {
	t.Helper()

	inst.CreateUser(t, accessKey, secretKey, auth.RoleUserPlus)
	client := inst.S3ClientForCredentials(accessKey, secretKey)
	_, err := client.CreateBucket(t.Context(), &s3.CreateBucketInput{Bucket: aws.String(bucket)})
	require.NoError(t, err)
	return client
}

// getFreePort finds an available TCP port.
func getFreePort(t *testing.T) int {
	t.Helper()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to get free port: %v", err)
	}
	tcpAddr, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatal("listener address is not *net.TCPAddr")
	}
	port := tcpAddr.Port
	l.Close()
	return port
}

// waitForReady polls versitygw until it responds or the timeout expires.
func waitForReady(t *testing.T, inst *VersityGWInstance) {
	t.Helper()

	client := inst.S3Client()
	const startupTimeout = 30 * time.Second
	deadline := time.Now().Add(startupTimeout)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		_, err := client.ListBuckets(ctx, &s3.ListBucketsInput{})
		cancel()
		if err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}

	t.Fatalf("versitygw did not become ready within %v at %s", startupTimeout, inst.Endpoint)
}
