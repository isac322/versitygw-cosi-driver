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
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"
)

type stalledIdentity struct {
	cosi.UnimplementedIdentityServer
	started chan struct{}
}

func (s *stalledIdentity) DriverGetInfo(ctx context.Context, _ *cosi.DriverGetInfoRequest) (*cosi.DriverGetInfoResponse, error) {
	close(s.started)
	<-ctx.Done()
	return nil, status.Error(codes.Canceled, "RPC canceled")
}

func TestStopServerBoundsGracefulShutdown(t *testing.T) {
	t.Parallel()

	listener := bufconn.Listen(4096)
	server := grpc.NewServer()
	identity := &stalledIdentity{started: make(chan struct{})}
	cosi.RegisterIdentityServer(server, identity)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	conn, err := grpc.NewClient("passthrough:///test",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	rpcErr := make(chan error, 1)
	go func() {
		_, err := cosi.NewIdentityClient(conn).DriverGetInfo(ctx, &cosi.DriverGetInfoRequest{})
		rpcErr <- err
	}()
	select {
	case <-identity.started:
	case <-ctx.Done():
		t.Fatal("RPC did not reach the server")
	}

	shutdownDone := make(chan struct{})
	go func() {
		stopServer(server, 25*time.Millisecond)
		close(shutdownDone)
	}()
	select {
	case <-shutdownDone:
	case <-ctx.Done():
		t.Fatal("shutdown did not stop a stalled RPC")
	}
	require.Equal(t, codes.Unavailable, status.Code(<-rpcErr))
}
