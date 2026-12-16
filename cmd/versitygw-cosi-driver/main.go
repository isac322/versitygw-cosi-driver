// Package main is the entry point for the versitygw COSI driver.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "github.com/KimMachineGun/automemlimit"
	"google.golang.org/grpc"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"

	"github.com/isac322/versitygw-cosi-driver/internal/config"
	"github.com/isac322/versitygw-cosi-driver/internal/driver"
	"github.com/isac322/versitygw-cosi-driver/internal/state"
	"github.com/isac322/versitygw-cosi-driver/internal/version"
	"github.com/isac322/versitygw-cosi-driver/internal/versitygw"
)

func main() {
	var cfg config.Config

	flag.StringVar(&cfg.Endpoint, "endpoint", envOrDefault("COSI_ENDPOINT", "unix:///var/lib/cosi/cosi.sock"), "Path or unix:// URL for the COSI Unix socket")
	flag.StringVar(&cfg.DriverName, "driver-name", envOrDefault("DRIVER_NAME", ""), "COSI driver name (required)")
	flag.StringVar(&cfg.S3Endpoint, "versitygw-s3-endpoint", envOrDefault("VERSITYGW_S3_ENDPOINT", "http://localhost:7070"), "versitygw S3 API endpoint URL")
	flag.StringVar(&cfg.S3AdvertisedEndpoint, "versitygw-s3-advertised-endpoint", envOrDefault("VERSITYGW_S3_ADVERTISED_ENDPOINT", ""), "S3 endpoint URL advertised to workloads (defaults to the S3 API endpoint)")
	flag.StringVar(&cfg.S3AddressingStyle, "versitygw-s3-addressing-style", envOrDefault("VERSITYGW_S3_ADDRESSING_STYLE", ""), "S3 addressing style advertised to workloads (path or virtual; defaults to path)")
	flag.StringVar(&cfg.AdminEndpoint, "versitygw-admin-endpoint", envOrDefault("VERSITYGW_ADMIN_ENDPOINT", "http://localhost:7071"), "versitygw Admin API endpoint URL")
	flag.StringVar(&cfg.AdminAccessKey, "admin-access", "", "versitygw admin access key")
	flag.StringVar(&cfg.AdminSecretKey, "admin-secret", "", "versitygw admin secret key")
	flag.StringVar(&cfg.IdentityMode, "versitygw-identity-mode", os.Getenv("VERSITYGW_IDENTITY_MODE"), "Grant identity mode: legacy-admin or standalone-iam")
	flag.StringVar(&cfg.IAMEndpoint, "versitygw-iam-endpoint", os.Getenv("VERSITYGW_IAM_ENDPOINT"), "VersityGW standalone IAM API endpoint URL")
	flag.StringVar(&cfg.IAMAccessKey, "iam-access", "", "IAM API access key (defaults to admin-access)")
	flag.StringVar(&cfg.IAMSecretKey, "iam-secret", "", "IAM API secret key (defaults to admin-secret)")
	flag.StringVar(&cfg.StateNamespace, "state-namespace", os.Getenv("DRIVER_STATE_NAMESPACE"), "Namespace for grant state Secrets (defaults to POD_NAMESPACE)")
	flag.StringVar(&cfg.Region, "region", envOrDefault("VERSITYGW_REGION", ""), "S3 region")

	klog.InitFlags(nil)
	flag.Parse()

	// Read credentials after parsing so flag usage never prints them as defaults.
	if cfg.AdminAccessKey == "" {
		cfg.AdminAccessKey = os.Getenv("VERSITYGW_ADMIN_ACCESS")
	}
	if cfg.AdminSecretKey == "" {
		cfg.AdminSecretKey = os.Getenv("VERSITYGW_ADMIN_SECRET")
	}
	if cfg.IAMAccessKey == "" {
		cfg.IAMAccessKey = os.Getenv("VERSITYGW_IAM_ACCESS")
	}
	if cfg.IAMSecretKey == "" {
		cfg.IAMSecretKey = os.Getenv("VERSITYGW_IAM_SECRET")
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		klog.Fatalf("Invalid configuration: %v", err)
	}

	client := versitygw.NewClientWithRegion(cfg.S3Endpoint, cfg.AdminEndpoint, cfg.AdminAccessKey, cfg.AdminSecretKey, cfg.Region)
	store, err := newGrantStore(cfg.StateNamespace, cfg.IdentityMode == config.IdentityModeStandaloneIAM)
	if err != nil {
		klog.Fatalf("Failed to configure grant state: %v", err)
	}
	var iam *versitygw.IAMClient
	if cfg.IdentityMode == config.IdentityModeStandaloneIAM {
		iam = versitygw.NewIAMClient(cfg.IAMEndpoint, cfg.IAMAccessKey, cfg.IAMSecretKey)
	}

	socketPath, err := config.PrepareUnixSocket(cfg.Endpoint)
	if err != nil {
		klog.Fatalf("Failed to prepare socket: %v", err)
	}

	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", socketPath)
	if err != nil {
		klog.Fatalf("Failed to listen on %s: %v", socketPath, err)
	}

	server := grpc.NewServer(grpc.ConnectionTimeout(5 * time.Second))
	cosi.RegisterIdentityServer(server, driver.NewIdentityServer(cfg.DriverName))
	style := cosi.S3AddressingStyle_PATH
	if cfg.S3AddressingStyle == "virtual" {
		style = cosi.S3AddressingStyle_VIRTUAL
	}
	cosi.RegisterProvisionerServer(server, driver.NewProvisionerServerWithIdentity(client, cfg.S3AdvertisedEndpoint, cfg.Region, style, iam, store))

	signalCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()
	go func() {
		<-signalCtx.Done()
		klog.InfoS("Received shutdown signal")
		stopGRPCServer(server, 15*time.Second)
	}()

	v := version.Get()
	klog.InfoS("Starting versitygw COSI driver",
		"version", v.Version, "go", v.GoVersion, "commit", v.Commit, "commitTime", v.CommitTime, "modified", v.Modified,
		"socket", socketPath, "s3Endpoint", cfg.S3Endpoint, "identityMode", cfg.IdentityMode, "grantStateEnabled", store != nil)
	if err := server.Serve(listener); err != nil {
		klog.Fatalf("Failed to serve: %v", err)
	}
}

func newGrantStore(namespace string, required bool) (state.Store, error) {
	if namespace == "" && !required {
		return nil, nil
	}
	inCluster, err := rest.InClusterConfig()
	if errors.Is(err, rest.ErrNotInCluster) && !required {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load in-cluster Kubernetes configuration: %w", err)
	}
	client, err := coreclient.NewForConfig(inCluster)
	if err != nil {
		return nil, fmt.Errorf("create Kubernetes Secret client: %w", err)
	}
	return state.NewKubeSecretStore(client.Secrets(namespace)), nil
}

func stopGRPCServer(server *grpc.Server, timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		server.GracefulStop()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		klog.InfoS("Graceful shutdown timed out; stopping gRPC server")
		server.Stop()
	}
}

func envOrDefault(key, defaultVal string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return defaultVal
}
