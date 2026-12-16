package config

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"time"
)

func socketPath(endpoint string) (string, error) {
	path := strings.TrimPrefix(endpoint, "unix://")
	if !strings.HasPrefix(path, "/") || !strings.HasSuffix(path, ".sock") || strings.ContainsRune(path, 0) {
		return "", errors.New("endpoint must be an absolute Unix socket path ending in .sock")
	}
	for component := range strings.SplitSeq(path, "/") {
		if component == ".." {
			return "", errors.New("endpoint must not contain parent directory traversal")
		}
	}
	return path, nil
}

// PrepareUnixSocket returns the listen path after removing a confirmed stale socket, if any.
func PrepareUnixSocket(endpoint string) (string, error) {
	path, err := socketPath(endpoint)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return path, nil
	}
	if err != nil {
		return "", fmt.Errorf("inspect COSI socket: %w", err)
	}
	if info.Mode().Type() != os.ModeSocket {
		return "", errors.New("COSI socket path is occupied by a non-socket file")
	}

	probe := net.Dialer{Timeout: 200 * time.Millisecond}
	conn, err := probe.DialContext(context.Background(), "unix", path)
	if err == nil {
		_ = conn.Close()
		return "", errors.New("COSI socket already has a listener")
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return "", fmt.Errorf("cannot confirm COSI socket is stale: %w", err)
	}

	current, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("recheck COSI socket: %w", err)
	}
	if current.Mode().Type() != os.ModeSocket || !os.SameFile(info, current) {
		return "", errors.New("COSI socket changed while checking whether it was stale")
	}
	if err := os.Remove(path); err != nil {
		return "", fmt.Errorf("remove stale COSI socket: %w", err)
	}
	return path, nil
}
