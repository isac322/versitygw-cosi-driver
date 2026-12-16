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

	flag.StringVar(&cfg.Endpoint, "endpoint", envOrDefault("COSI_ENDPOINT", "unix:///var/lib/cosi/cosi.sock"), "Path or unix:// URL for the COSI Unix socket")
	flag.StringVar(&cfg.DriverName, "driver-name", envOrDefault("DRIVER_NAME", ""), "COSI driver name (required)")
	flag.StringVar(&cfg.S3Endpoint, "versitygw-s3-endpoint", envOrDefault("VERSITYGW_S3_ENDPOINT", "http://localhost:7070"), "versitygw S3 API endpoint URL")
	flag.StringVar(&cfg.S3AdvertisedEndpoint, "versitygw-s3-advertised-endpoint", envOrDefault("VERSITYGW_S3_ADVERTISED_ENDPOINT", ""), "S3 endpoint URL advertised to workloads (defaults to the S3 API endpoint)")
	flag.StringVar(&cfg.S3AddressingStyle, "versitygw-s3-addressing-style", envOrDefault("VERSITYGW_S3_ADDRESSING_STYLE", ""), "S3 addressing style advertised to workloads (path or virtual; defaults to path)")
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
	cosi.RegisterProvisionerServer(server, driver.NewProvisionerServerWithAddressing(client, cfg.S3AdvertisedEndpoint, cfg.Region, style))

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
		"socket", socketPath, "s3Endpoint", cfg.S3Endpoint, "adminEndpoint", cfg.AdminEndpoint)
	if err := server.Serve(listener); err != nil {
		klog.Fatalf("Failed to serve: %v", err)
	}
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
