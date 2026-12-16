package config

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"
)

func unixSocketPath(endpoint string) (string, error) {
	path := endpoint
	if strings.HasPrefix(endpoint, "unix://") {
		u, err := url.Parse(endpoint)
		if err != nil || u.Host != "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || strings.Contains(endpoint, "#") {
			return "", errors.New("unix endpoint must not contain an authority, query, or fragment")
		}
		path = u.Path
	}
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") ||
		!strings.HasSuffix(path, ".sock") || strings.ContainsAny(path, "\x00?#") {
		return "", errors.New("endpoint must be an absolute Unix socket path ending in .sock (optionally prefixed with unix://)")
	}
	for segment := range strings.SplitSeq(path, "/") {
		if segment == ".." {
			return "", errors.New("endpoint must not contain .. path segments")
		}
	}
	return path, nil
}

// PrepareUnixSocket resolves the endpoint and removes a stale socket before listening.
func PrepareUnixSocket(endpoint string) (string, error) {
	path, err := unixSocketPath(endpoint)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return path, nil
	}
	if err != nil {
		return "", fmt.Errorf("inspect socket: %w", err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return "", fmt.Errorf("socket path %q is not a Unix socket", path)
	}
	dialer := net.Dialer{Timeout: 200 * time.Millisecond}
	conn, err := dialer.DialContext(context.Background(), "unix", path)
	if err == nil {
		_ = conn.Close()
		return "", fmt.Errorf("socket %q is already in use", path)
	}
	// A timeout or permission error does not establish that the listener is gone.
	if !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("probe socket: %w", err)
	}
	current, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return path, nil
	}
	if err != nil {
		return "", fmt.Errorf("inspect stale socket: %w", err)
	}
	if !os.SameFile(info, current) {
		return "", fmt.Errorf("socket path %q changed during startup", path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("remove stale socket: %w", err)
	}
	return path, nil
}
