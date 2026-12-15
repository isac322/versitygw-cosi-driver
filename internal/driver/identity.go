// Package driver implements the COSI identity and provisioner servers.
package driver

import (
	"context"

	cosi "sigs.k8s.io/container-object-storage-interface/proto"
)

// IdentityServer implements the COSI IdentityServer interface.
type IdentityServer struct {
	cosi.UnimplementedIdentityServer

	driverName string
}

// NewIdentityServer creates a new IdentityServer with the given driver name.
func NewIdentityServer(driverName string) *IdentityServer {
	return &IdentityServer{driverName: driverName}
}

// DriverGetInfo returns the driver name and supported object storage protocols.
func (s *IdentityServer) DriverGetInfo(_ context.Context, _ *cosi.DriverGetInfoRequest) (*cosi.DriverGetInfoResponse, error) {
	return &cosi.DriverGetInfoResponse{
		Name:               s.driverName,
		SupportedProtocols: []*cosi.ObjectProtocol{{Type: cosi.ObjectProtocol_S3}},
	}, nil
}
