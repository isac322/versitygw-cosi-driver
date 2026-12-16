// Package config provides configuration parsing and validation for the COSI driver.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
)

// DefaultRegion is the default AWS region used when none is specified.
const DefaultRegion = "us-east-1"

const (
	// IdentityModeLegacyAdmin provisions credentials through the Admin API.
	IdentityModeLegacyAdmin = "legacy-admin"
	// IdentityModeStandaloneIAM provisions credentials through the IAM Query API.
	IdentityModeStandaloneIAM = "standalone-iam"
)

const maxCOSIStringBytes = 128

// The pinned sidecar applies DNS-1035 validation to each dot-separated label.
var dns1035Label = regexp.MustCompile(`^[a-z]([-a-z0-9]*[a-z0-9])?$`)

// Config holds the driver configuration parsed from flags and environment variables.
type Config struct {
	Endpoint             string
	DriverName           string
	S3Endpoint           string
	S3AdvertisedEndpoint string
	S3AddressingStyle    string
	AdminEndpoint        string
	AdminAccessKey       string
	AdminSecretKey       string
	IdentityMode         string
	IAMEndpoint          string
	IAMAccessKey         string
	IAMSecretKey         string
	StateNamespace       string
	Region               string
}

// ApplyDefaults fills in default values for optional fields.
func (c *Config) ApplyDefaults() {
	if c.IdentityMode == "" {
		c.IdentityMode = IdentityModeLegacyAdmin
	}
	if c.IAMAccessKey == "" && c.IAMSecretKey == "" {
		c.IAMAccessKey, c.IAMSecretKey = c.AdminAccessKey, c.AdminSecretKey
	}
	if c.StateNamespace == "" {
		c.StateNamespace = os.Getenv("POD_NAMESPACE")
	}
	if c.Region == "" {
		c.Region = DefaultRegion
	}
	if c.S3AdvertisedEndpoint == "" {
		c.S3AdvertisedEndpoint = c.S3Endpoint
	}
	if c.S3AddressingStyle == "" {
		c.S3AddressingStyle = "path"
	}
}

// Validate reports the first missing or invalid configuration field.
func (c *Config) Validate() error {
	if _, err := unixSocketPath(c.Endpoint); err != nil {
		return err
	}
	if c.DriverName == "" {
		return errors.New("driver-name is required")
	}
	if len(c.DriverName) > 63 {
		return errors.New("driver-name must be no more than 63 bytes")
	}
	for label := range strings.SplitSeq(c.DriverName, ".") {
		if !dns1035Label.MatchString(label) {
			return fmt.Errorf("driver-name label %q must be a DNS-1035 label", label)
		}
	}
	if c.S3Endpoint == "" {
		return errors.New("versitygw-s3-endpoint is required")
	}
	if _, err := parseHTTPURL("versitygw-s3-endpoint", c.S3Endpoint); err != nil {
		return err
	}
	advertised := c.S3AdvertisedEndpoint
	if advertised == "" {
		advertised = c.S3Endpoint
	}
	u, err := parseHTTPURL("versitygw-s3-advertised-endpoint", advertised)
	if err != nil {
		return err
	}
	if len(advertised) > maxCOSIStringBytes {
		return fmt.Errorf("versitygw-s3-advertised-endpoint must be no more than %d bytes", maxCOSIStringBytes)
	}
	if len(c.Region) > maxCOSIStringBytes {
		return fmt.Errorf("region must be no more than %d bytes", maxCOSIStringBytes)
	}
	switch c.S3AddressingStyle {
	case "", "path":
	case "virtual":
		host, _, _ := strings.Cut(u.Hostname(), "%") // Strip an IPv6 zone, if present.
		if (u.Path != "" && u.EscapedPath() != "/") || net.ParseIP(host) != nil || strings.Contains(host, ":") {
			return errors.New("virtual addressing requires an advertised S3 endpoint with a DNS hostname and no path prefix")
		}
	default:
		return errors.New("versitygw-s3-addressing-style must be path or virtual")
	}
	switch c.IdentityMode {
	case "", IdentityModeLegacyAdmin:
		if c.AdminEndpoint == "" {
			return errors.New("versitygw-admin-endpoint is required")
		}
	case IdentityModeStandaloneIAM:
		if c.IAMEndpoint == "" {
			return errors.New("versitygw-iam-endpoint is required in standalone-iam mode")
		}
		if c.StateNamespace == "" {
			return errors.New("state-namespace or POD_NAMESPACE is required in standalone-iam mode")
		}
	default:
		return errors.New("versitygw-identity-mode must be legacy-admin or standalone-iam")
	}
	if c.AdminEndpoint != "" {
		if _, err := parseHTTPURL("versitygw-admin-endpoint", c.AdminEndpoint); err != nil {
			return err
		}
	}
	if c.IAMEndpoint != "" {
		if _, err := parseHTTPURL("versitygw-iam-endpoint", c.IAMEndpoint); err != nil {
			return err
		}
	}
	if (c.IAMAccessKey == "") != (c.IAMSecretKey == "") {
		return errors.New("iam-access and iam-secret must be configured together")
	}
	if c.AdminAccessKey == "" {
		return errors.New("admin-access is required")
	}
	if c.AdminSecretKey == "" {
		return errors.New("admin-secret is required")
	}
	return nil
}

func parseHTTPURL(field, value string) (*url.URL, error) {
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.ForceQuery || u.RawQuery != "" || strings.Contains(value, "#") {
		return nil, fmt.Errorf("%s must be an HTTP(S) URL with a host and without userinfo, a query, or a fragment", field)
	}
	return u, nil
}
