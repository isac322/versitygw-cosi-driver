package config

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRejectSocketEndpoints(t *testing.T) {
	t.Parallel()

	for _, endpoint := range []string{
		"", "relative.sock", "unix://server/path.sock", "tcp:///path.sock", "/no-suffix",
		"/prefix/../cosi.sock", "unix:///prefix/%2e%2e/cosi.sock", "unix:////server/path.sock", "unix:///path?other.sock",
	} {
		t.Run(endpoint, func(t *testing.T) {
			t.Parallel()

			cfg := validConfig()
			cfg.Endpoint = endpoint
			require.ErrorContains(t, cfg.Validate(), "endpoint")
			_, err := PrepareUnixSocket(endpoint)
			require.ErrorContains(t, err, "endpoint")
		})
	}
}

func TestSocket(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	t.Run("missing", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(dir, "missing.sock")
		resolved, err := PrepareUnixSocket("unix://" + path)
		require.NoError(t, err)
		require.Equal(t, path, resolved)
		require.NoFileExists(t, path)
	})
	t.Run("non-sockets", func(t *testing.T) {
		t.Parallel()

		file := filepath.Join(dir, "file.sock")
		require.NoError(t, os.WriteFile(file, []byte("keep"), 0o600))
		folder := filepath.Join(dir, "dir.sock")
		require.NoError(t, os.Mkdir(folder, 0o700))
		link := filepath.Join(dir, "link.sock")
		require.NoError(t, os.Symlink(file, link))
		for _, path := range []string{file, folder, link} {
			_, err := PrepareUnixSocket(path)
			require.ErrorContains(t, err, "not a Unix socket")
		}
		contents, err := os.ReadFile(file)
		require.NoError(t, err)
		require.Equal(t, "keep", string(contents))
		require.DirExists(t, folder)
		target, err := os.Readlink(link)
		require.NoError(t, err)
		require.Equal(t, file, target)
	})
	t.Run("live and then stale", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(dir, "driver.sock")
		listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		require.NoError(t, err)
		t.Cleanup(func() { _ = listener.Close() })
		listener.SetUnlinkOnClose(false)

		_, err = PrepareUnixSocket(path)
		require.ErrorContains(t, err, "already in use")
		info, err := os.Lstat(path)
		require.NoError(t, err)
		require.NotZero(t, info.Mode()&os.ModeSocket)

		require.NoError(t, listener.Close())
		resolved, err := PrepareUnixSocket(path)
		require.NoError(t, err)
		require.Equal(t, path, resolved)
		replacement, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		require.NoError(t, err, "a new listener must be able to bind the stale path")
		require.NoError(t, replacement.Close())
	})
}
