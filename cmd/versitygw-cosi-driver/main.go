// Package main is the entry point for the versitygw COSI driver.
package main

import (
	"context"
	"flag"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "github.com/KimMachineGun/automemlimit"
	"google.golang.org/grpc"
	"k8s.io/klog/v2"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"

	"github.com/isac322/versitygw-cosi-driver/internal/config"
	"github.com/isac322/versitygw-cosi-driver/internal/driver"
	"github.com/isac322/versitygw-cosi-driver/internal/version"
	"github.com/isac322/versitygw-cosi-driver/internal/versitygw"
)

func main() {
	var cfg config.Config

	flag.StringVar(&cfg.Endpoint, "endpoint", envOrDefault("COSI_ENDPOINT", config.DefaultEndpoint), "Path to the COSI Unix socket")
	flag.StringVar(&cfg.DriverName, "driver-name", envOrDefault("DRIVER_NAME", ""), "COSI driver name (required)")
	flag.StringVar(&cfg.S3Endpoint, "versitygw-s3-endpoint", envOrDefault("VERSITYGW_S3_ENDPOINT", "http://localhost:7070"), "versitygw S3 API endpoint URL")
	flag.StringVar(&cfg.S3AdvertisedEndpoint, "versitygw-s3-advertised-endpoint", envOrDefault("VERSITYGW_S3_ADVERTISED_ENDPOINT", ""), "S3 endpoint returned to bucket consumers (defaults to the S3 API endpoint)")
	flag.StringVar(&cfg.AdminEndpoint, "versitygw-admin-endpoint", envOrDefault("VERSITYGW_ADMIN_ENDPOINT", "http://localhost:7071"), "versitygw Admin API endpoint URL")
	flag.StringVar(&cfg.AdminAccessKey, "admin-access", envOrDefault("VERSITYGW_ADMIN_ACCESS", ""), "versitygw admin access key")
	flag.StringVar(&cfg.AdminSecretKey, "admin-secret", envOrDefault("VERSITYGW_ADMIN_SECRET", ""), "versitygw admin secret key")
	flag.StringVar(&cfg.Region, "region", envOrDefault("VERSITYGW_REGION", ""), "S3 region")

	klog.InitFlags(nil)
	flag.Parse()

	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		klog.Fatalf("Invalid configuration: %v", err)
	}

	client := versitygw.NewClientWithRegion(cfg.S3Endpoint, cfg.AdminEndpoint, cfg.AdminAccessKey, cfg.AdminSecretKey, cfg.Region)

	socketPath, err := config.PrepareUnixSocket(cfg.Endpoint)
	if err != nil {
		klog.Fatalf("Failed to prepare COSI socket: %v", err)
	}

	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", socketPath)
	if err != nil {
		klog.Fatalf("Failed to listen on %s: %v", socketPath, err)
	}
	defer listener.Close()

	server := newGRPCServer()
	cosi.RegisterIdentityServer(server, driver.NewIdentityServer(cfg.DriverName))
	cosi.RegisterProvisionerServer(server, driver.NewProvisionerServer(client, cfg.S3AdvertisedEndpoint, cfg.Region))

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	v := version.Get()
	klog.InfoS("Starting versitygw COSI driver",
		"version", v.Version, "go", v.GoVersion, "commit", v.Commit, "commitTime", v.CommitTime, "modified", v.Modified,
		"socket", socketPath)

	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()
	select {
	case err := <-serveErr:
		if err != nil {
			klog.Fatalf("Failed to serve: %v", err)
		}
	case sig := <-sigCh:
		klog.InfoS("Received signal, shutting down", "signal", sig)
		stopServer(server, 15*time.Second)
	}
}

func newGRPCServer() *grpc.Server {
	// Stop waits for accepted connections to finish their HTTP/2 handshakes.
	return grpc.NewServer(grpc.ConnectionTimeout(5 * time.Second))
}

func stopServer(server *grpc.Server, timeout time.Duration) {
	stopped := make(chan struct{})
	go func() {
		server.GracefulStop()
		close(stopped)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-stopped:
	case <-timer.C:
		server.Stop()
	}
}

func envOrDefault(key, defaultVal string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return defaultVal
}
