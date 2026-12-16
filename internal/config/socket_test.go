package config

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateUnixSocketEndpoint(t *testing.T) {
	t.Parallel()

	for _, endpoint := range []string{"/var/lib/cosi/cosi.sock", "unix:///var/lib/cosi/cosi.sock", "/var/lib/cosi..old/driver.sock"} {
		cfg := validConfig()
		cfg.Endpoint = endpoint
		require.NoError(t, cfg.Validate())
	}
	for _, endpoint := range []string{"", "cosi.sock", "unix://cosi.sock", "tcp:///cosi.sock", "/cosi", "/var/../cosi.sock", "unix:///var/../cosi.sock", "/invalid\x00.sock"} {
		cfg := validConfig()
		cfg.Endpoint = endpoint
		require.ErrorContains(t, cfg.Validate(), "endpoint", "%q", endpoint)
	}
}

func TestPrepareUnixSocket(t *testing.T) {
	t.Parallel()

	t.Run("missing", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "cosi.sock")
		prepared, err := PrepareUnixSocket("unix://" + path)
		require.NoError(t, err)
		require.Equal(t, path, prepared)
	})

	t.Run("regular_file", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "cosi.sock")
		require.NoError(t, os.WriteFile(path, []byte("keep"), 0o600))
		_, err := PrepareUnixSocket(path)
		require.Error(t, err)
		contents, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, "keep", string(contents))
	})

	t.Run("directory", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "cosi.sock")
		require.NoError(t, os.Mkdir(path, 0o700))
		_, err := PrepareUnixSocket(path)
		require.Error(t, err)
		require.DirExists(t, path)
	})

	t.Run("symlink", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		path := filepath.Join(dir, "cosi.sock")
		target := filepath.Join(dir, "missing.sock")
		require.NoError(t, os.Symlink(target, path))
		_, err := PrepareUnixSocket(path)
		require.Error(t, err)
		link, err := os.Readlink(path)
		require.NoError(t, err)
		require.Equal(t, target, link)
	})

	t.Run("live_then_stale", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "cosi.sock")
		listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", path)
		require.NoError(t, err)
		t.Cleanup(func() { _ = listener.Close() })
		unixListener, ok := listener.(*net.UnixListener)
		require.True(t, ok)
		unixListener.SetUnlinkOnClose(false)

		_, err = PrepareUnixSocket(path)
		require.ErrorContains(t, err, "already has a listener")
		info, err := os.Lstat(path)
		require.NoError(t, err)
		require.Equal(t, os.ModeSocket, info.Mode().Type())

		require.NoError(t, listener.Close())
		prepared, err := PrepareUnixSocket(path)
		require.NoError(t, err)
		require.Equal(t, path, prepared)
		_, err = os.Lstat(path)
		require.ErrorIs(t, err, os.ErrNotExist)
	})
}
