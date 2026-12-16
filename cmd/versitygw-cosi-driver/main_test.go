package main

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

func TestEnvOrDefault_ReturnsEnvValue(t *testing.T) {
	t.Setenv("TEST_ENV_OR_DEFAULT_SET", "from-env")

	got := envOrDefault("TEST_ENV_OR_DEFAULT_SET", "fallback")
	require.Equal(t, "from-env", got)
}

func TestEnvOrDefault_ReturnsDefault(t *testing.T) {
	t.Parallel()

	got := envOrDefault("TEST_ENV_OR_DEFAULT_UNSET_KEY", "fallback")
	require.Equal(t, "fallback", got)
}

func TestStopGRPCServerBoundsInFlightRequests(t *testing.T) {
	t.Parallel()

	listener := bufconn.Listen(64 * 1024)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()

	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	server := grpc.NewServer(grpc.UnaryInterceptor(func(_ context.Context, _ any, _ *grpc.UnaryServerInfo, _ grpc.UnaryHandler) (any, error) {
		close(entered)
		<-release // Simulate a handler that does not finish when its context is canceled.
		return nil, status.Error(codes.Internal, "test handler released")
	}))
	healthpb.RegisterHealthServer(server, health.NewServer())
	t.Cleanup(server.Stop)
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()

	conn, err := grpc.NewClient("passthrough:///cosi", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	rpc := make(chan error, 1)
	go func() {
		_, err := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
		rpc <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	go stopGRPCServer(server, 20*time.Millisecond)
	select {
	case err := <-rpc:
		require.Equal(t, codes.Unavailable, status.Code(err))
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case err := <-served:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
