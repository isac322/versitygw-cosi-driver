package driver

import (
	"testing"

	"github.com/stretchr/testify/require"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"
)

func TestDriverGetInfo(t *testing.T) {
	t.Parallel()

	const name = "versitygw.cosi.dev"
	server := NewIdentityServer(name)
	info, err := server.DriverGetInfo(t.Context(), &cosi.DriverGetInfoRequest{})
	require.NoError(t, err)
	require.Equal(t, name, info.GetName())
	require.Len(t, info.GetSupportedProtocols(), 1)
	require.Equal(t, cosi.ObjectProtocol_S3, info.GetSupportedProtocols()[0].GetType())
}
