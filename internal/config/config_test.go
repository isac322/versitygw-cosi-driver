package config

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStandaloneIAMConfiguration(t *testing.T) {
	t.Parallel()

	cfg := validConfig()
	cfg.IdentityMode = IdentityModeStandaloneIAM
	cfg.AdminEndpoint = ""
	cfg.IAMEndpoint = "https://iam.example.test/query"
	cfg.StateNamespace = "grant-state"
	cfg.ApplyDefaults()
	require.Equal(t, cfg.AdminAccessKey, cfg.IAMAccessKey)
	require.Condition(t, func() bool {
		return cfg.AdminSecretKey == cfg.IAMSecretKey
	}, "IAM secret did not inherit the configured S3 credential")
	require.NoError(t, cfg.Validate())

	for _, invalid := range []string{"", "ftp://iam.example.test", "http://iam.example.test?", "http://iam.example.test/#", "http://user:password@iam.example.test"} {
		broken := cfg
		broken.IAMEndpoint = invalid
		require.ErrorContains(t, broken.Validate(), "versitygw-iam-endpoint")
	}
	broken := cfg
	broken.StateNamespace = ""
	require.ErrorContains(t, broken.Validate(), "state-namespace")
	broken = cfg
	broken.IAMSecretKey = ""
	require.ErrorContains(t, broken.Validate(), "iam-access and iam-secret")
	broken = cfg
	broken.IdentityMode = "unknown"
	require.ErrorContains(t, broken.Validate(), "versitygw-identity-mode")
}

// validConfig returns a Config with all required fields set to valid values.
func validConfig() Config {
	return Config{
		Endpoint:       "unix:///var/lib/cosi/cosi.sock",
		DriverName:     "versitygw.cosi.dev",
		S3Endpoint:     "https://s3.example.com",
		AdminEndpoint:  "https://admin.example.com",
		AdminAccessKey: "AKID",
		AdminSecretKey: "SECRET",
		Region:         "us-east-1",
	}
}

func TestConfigValidation(t *testing.T) {
	t.Parallel()

	t.Run("TC-U-001_valid_config_with_all_required_fields", func(t *testing.T) {
		t.Parallel()

		cfg := validConfig()
		err := cfg.Validate()
		require.NoError(t, err)
	})

	t.Run("TC-U-002_missing_s3_endpoint", func(t *testing.T) {
		t.Parallel()

		cfg := validConfig()
		cfg.S3Endpoint = ""
		err := cfg.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "s3-endpoint")
	})

	t.Run("TC-U-003_missing_admin_endpoint", func(t *testing.T) {
		t.Parallel()

		cfg := validConfig()
		cfg.AdminEndpoint = ""
		err := cfg.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "admin-endpoint")
	})

	t.Run("TC-U-004_missing_access_key", func(t *testing.T) {
		t.Parallel()

		cfg := validConfig()
		cfg.AdminAccessKey = ""
		err := cfg.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "admin-access")
	})

	t.Run("TC-U-005_missing_secret_key", func(t *testing.T) {
		t.Parallel()

		cfg := validConfig()
		cfg.AdminSecretKey = ""
		err := cfg.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "admin-secret")
	})

	t.Run("TC-U-006_invalid_endpoint_url_format", func(t *testing.T) {
		t.Parallel()

		cfg := validConfig()
		cfg.S3Endpoint = "not-a-url"
		err := cfg.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "s3-endpoint")
	})

	t.Run("TC-U-007_default_region_applied", func(t *testing.T) {
		t.Parallel()

		cfg := validConfig()
		cfg.Region = ""
		cfg.ApplyDefaults()
		require.Equal(t, DefaultRegion, cfg.Region)
	})

	t.Run("TC-U-008_driver_name_required", func(t *testing.T) {
		t.Parallel()

		// Since 0.3.0, driver name is a required field with no default value.
		// The test spec mentions "default driver name applied", but the current
		// design requires driver-name explicitly. This test verifies that omitting
		// driver-name produces an error, which is the actual behavior.
		cfg := validConfig()
		cfg.DriverName = ""
		err := cfg.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "driver-name")
	})
}

func TestDriverNameMatchesSidecarValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		driverName string
		wantError  string
	}{
		{name: "dotted labels", driverName: "driver-2.example"},
		{name: "63 bytes", driverName: strings.Repeat("a", 61) + ".b"},
		{name: "64 bytes", driverName: strings.Repeat("a", 62) + ".b", wantError: "63 bytes"},
		{name: "starts with digit", driverName: "driver.2example", wantError: "DNS-1035"},
		{name: "uppercase", driverName: "Driver.example", wantError: "DNS-1035"},
		{name: "underscore", driverName: "driver_name.example", wantError: "DNS-1035"},
		{name: "trailing hyphen", driverName: "driver-.example", wantError: "DNS-1035"},
		{name: "empty label", driverName: "driver..example", wantError: "DNS-1035"},
		{name: "trailing dot", driverName: "driver.example.", wantError: "DNS-1035"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := validConfig()
			cfg.DriverName = tt.driverName
			err := cfg.Validate()
			if tt.wantError == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantError)
		})
	}
}

func TestS3EndpointConfiguration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		management string
		advertised string
		style      string
		region     string
		wantError  string
	}{
		{name: "virtual host with port", advertised: "https://s3.example.com:7443/", style: "virtual"},
		{name: "path prefix", advertised: "http://127.0.0.1:9000/prefix", style: "path"},
		{name: "virtual path prefix", advertised: "https://s3.example.com/prefix", style: "virtual", wantError: "no path prefix"},
		{name: "virtual escaped slash", advertised: "https://s3.example.com/%2F", style: "virtual", wantError: "no path prefix"},
		{name: "virtual IPv4", advertised: "http://127.0.0.1", style: "virtual", wantError: "DNS hostname"},
		{name: "virtual IPv6", advertised: "http://[fe80::1%25en0]:9000", style: "virtual", wantError: "DNS hostname"},
		{name: "unknown style", style: "invalid", wantError: "must be path or virtual"},
		{name: "wire byte boundary", advertised: "https://s3.test/" + strings.Repeat("é", 56), region: strings.Repeat("é", 64)},
		{name: "oversize endpoint", advertised: "https://s3.test/" + strings.Repeat("é", 57), wantError: "versitygw-s3-advertised-endpoint must be no more than 128 bytes"},
		{name: "oversize region", region: strings.Repeat("é", 65), wantError: "region must be no more than 128 bytes"},
		{name: "oversize management endpoint inherited", management: "https://s3.test/" + strings.Repeat("x", 113), wantError: "versitygw-s3-advertised-endpoint must be no more than 128 bytes"},
		{name: "long management endpoint with separate advertised endpoint", management: "https://s3.test/" + strings.Repeat("x", 113), advertised: "https://public.s3.test"},
	}
	for i := range tests {
		tt := &tests[i]
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := validConfig()
			if tt.management != "" {
				cfg.S3Endpoint = tt.management
			}
			cfg.S3AdvertisedEndpoint = tt.advertised
			cfg.S3AddressingStyle = tt.style
			cfg.Region = tt.region
			cfg.ApplyDefaults()
			if tt.wantError != "" {
				require.ErrorContains(t, cfg.Validate(), tt.wantError)
				return
			}
			require.NoError(t, cfg.Validate())
			if tt.advertised == "" {
				require.Equal(t, cfg.S3Endpoint, cfg.S3AdvertisedEndpoint)
			}
			if tt.style == "" {
				require.Equal(t, "path", cfg.S3AddressingStyle)
			}
		})
	}
}

func TestHTTPEndpointValidation(t *testing.T) {
	t.Parallel()

	for name, invalidURL := range map[string]string{
		"other scheme":   "ftp://s3.example.com",
		"no host":        "https://:7070",
		"userinfo":       "https://private-user:private-password@s3.example.com",
		"malformed auth": "https://private-user:private-password@bad%host",
		"query":          "https://s3.example.com?token=private-password",
		"empty query":    "https://s3.example.com?",
		"fragment":       "https://s3.example.com#private-password",
		"empty fragment": "https://s3.example.com#",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg := validConfig()
			for name, field := range map[string]*string{
				"versitygw-s3-endpoint":            &cfg.S3Endpoint,
				"versitygw-admin-endpoint":         &cfg.AdminEndpoint,
				"versitygw-s3-advertised-endpoint": &cfg.S3AdvertisedEndpoint,
			} {
				original := *field
				*field = invalidURL
				err := cfg.Validate()
				require.ErrorContains(t, err, name)
				require.NotContains(t, err.Error(), "private-user")
				require.NotContains(t, err.Error(), "private-password")
				*field = original
			}
		})
	}
}

func TestApplyDefaultsPreservesExplicitRegion(t *testing.T) {
	t.Parallel()

	cfg := validConfig()
	cfg.Region = "eu-west-1"
	cfg.ApplyDefaults()
	require.Equal(t, "eu-west-1", cfg.Region)
}
