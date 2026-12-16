// Package config provides configuration parsing and validation for the COSI driver.
package config

import (
	"errors"
	"net/url"
	"strings"
)

// DefaultRegion is the default AWS region used when none is specified.
const DefaultRegion = "us-east-1"

// DefaultEndpoint is the default COSI Unix socket path.
const DefaultEndpoint = "/var/lib/cosi/cosi.sock"

// Config holds the driver configuration parsed from flags and environment variables.
type Config struct {
	Endpoint             string
	DriverName           string
	S3Endpoint           string
	S3AdvertisedEndpoint string
	AdminEndpoint        string
	AdminAccessKey       string
	AdminSecretKey       string
	Region               string
}

// ApplyDefaults fills in default values for optional fields.
func (c *Config) ApplyDefaults() {
	if c.Region == "" {
		c.Region = DefaultRegion
	}
	if c.S3AdvertisedEndpoint == "" {
		c.S3AdvertisedEndpoint = c.S3Endpoint
	}
}

// Validate checks that all required configuration fields are set.
// It returns an error describing the first missing required field.
func (c *Config) Validate() error {
	if c.DriverName == "" {
		return errors.New("driver-name is required")
	}
	if _, err := socketPath(c.Endpoint); err != nil {
		return err
	}
	for _, endpoint := range []struct{ name, value string }{
		{"versitygw-s3-endpoint", c.S3Endpoint},
		{"versitygw-admin-endpoint", c.AdminEndpoint},
		{"versitygw-s3-advertised-endpoint", c.S3AdvertisedEndpoint},
	} {
		if endpoint.value == "" && endpoint.name == "versitygw-s3-advertised-endpoint" {
			continue
		}
		if !validHTTPURL(endpoint.value) {
			return errors.New(endpoint.name + " must be an HTTP(S) URL with a host and without userinfo, query, or fragment")
		}
	}
	if c.AdminAccessKey == "" {
		return errors.New("admin-access is required")
	}
	if c.AdminSecretKey == "" {
		return errors.New("admin-secret is required")
	}
	return nil
}

func validHTTPURL(value string) bool {
	u, err := url.Parse(value)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") &&
		u.Hostname() != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery &&
		!strings.Contains(value, "#")
}
