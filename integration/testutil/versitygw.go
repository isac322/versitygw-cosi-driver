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
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// VersityGWInstance represents a running versitygw process for testing.
type VersityGWInstance struct {
	Endpoint      string // S3 API endpoint (http://127.0.0.1:<port>)
	AdminEndpoint string // Admin API endpoint (http://127.0.0.1:<port>)
	AccessKey     string
	SecretKey     string
	DataDir       string
	cmd           *exec.Cmd
}

// StartVersityGW launches an isolated versitygw instance with optional POSIX flags.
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
		cmd:           cmd,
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

// StartVersityGWSingleUser launches a VersityGW instance without --iam-dir (single-user mode).
// In this mode, only the root admin account exists and admin operations like CreateUser
// return ErrAdminMethodNotSupported.
func StartVersityGWSingleUser(t *testing.T) *VersityGWInstance {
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

	// No --iam-dir flag: single-user mode
	cmd := exec.Command(
		versitygwBin,
		"--access", accessKey,
		"--secret", secretKey,
		"--port", fmt.Sprintf(":%d", s3Port),
		"--admin-port", fmt.Sprintf(":%d", adminPort),
		"posix",
		dataDir,
	)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Start(); err != nil {
		t.Fatalf("failed to start versitygw (single-user): %v", err)
	}

	inst := &VersityGWInstance{
		Endpoint:      fmt.Sprintf("http://127.0.0.1:%d", s3Port),
		AdminEndpoint: fmt.Sprintf("http://127.0.0.1:%d", adminPort),
		AccessKey:     accessKey,
		SecretKey:     secretKey,
		DataDir:       dataDir,
		cmd:           cmd,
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

	cfg, err := config.LoadDefaultConfig(context.Background(),
		config.WithRegion("us-east-1"),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(inst.AccessKey, inst.SecretKey, "")),
	)
	if err != nil {
		t.Fatalf("failed to load AWS config: %v", err)
	}

	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(inst.Endpoint)
		o.UsePathStyle = true
	})

	const startupTimeout = 30 * time.Second
	deadline := time.Now().Add(startupTimeout)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		_, err := client.ListBuckets(ctx, &s3.ListBucketsInput{})
		cancel()
		if err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}

	t.Fatalf("versitygw did not become ready within %v at %s", startupTimeout, inst.Endpoint)
}
