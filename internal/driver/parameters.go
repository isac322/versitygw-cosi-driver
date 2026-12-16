package driver

import (
	"encoding/json"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	cosi "sigs.k8s.io/container-object-storage-interface/proto"

	"github.com/isac322/versitygw-cosi-driver/internal/versitygw"
)

// The allowed tag character set is ASCII: one byte and one UTF-16 code unit per character.
var tagCharacters = regexp.MustCompile(`^[a-zA-Z0-9 +\-=._:/@]*$`)

const expectedBucketOwnerParameter = "expectedBucketOwner"

func parseBucketImportOptions(protocols []*cosi.ObjectProtocol, parameters map[string]string) (*versitygw.BucketConfiguration, string, error) {
	owner, present := parameters[expectedBucketOwnerParameter]
	if present {
		if err := validateParametersSize(parameters); err != nil {
			return nil, "", err
		}
		if strings.TrimSpace(owner) == "" {
			return nil, "", status.Error(codes.InvalidArgument, "expectedBucketOwner must not be empty")
		}
		parameters = maps.Clone(parameters)
		delete(parameters, expectedBucketOwnerParameter)
	}
	options, err := parseBucketOptions(protocols, parameters)
	return options, owner, err
}

func parseBucketOptions(protocols []*cosi.ObjectProtocol, parameters map[string]string) (*versitygw.BucketConfiguration, error) {
	for _, protocol := range protocols {
		if err := validateProtocol(protocol); err != nil {
			return nil, err
		}
	}
	if err := validateParametersSize(parameters); err != nil {
		return nil, err
	}
	if len(parameters) == 0 {
		return nil, nil
	}

	config := &versitygw.BucketConfiguration{}
	for key, value := range parameters {
		switch {
		case key == expectedBucketOwnerParameter:
			return nil, status.Error(codes.InvalidArgument, "expectedBucketOwner is only supported for static bucket import")
		case key == "versioning":
			if value != "Enabled" {
				return nil, status.Error(codes.InvalidArgument, "versioning must be Enabled")
			}
			config.Versioning = true
		case key == "corsRules":
			rules, err := parseCORSRules(value)
			if err != nil {
				return nil, err
			}
			config.CORSRules = rules
		case strings.HasPrefix(key, "tag."):
			tag := strings.TrimPrefix(key, "tag.")
			if !validTag(tag, value) {
				return nil, status.Error(codes.InvalidArgument, "invalid bucket tag key or value")
			}
			if len(config.Tags) == 50 {
				return nil, status.Error(codes.InvalidArgument, "at most 50 bucket tags are allowed")
			}
			config.Tags = append(config.Tags, types.Tag{Key: aws.String(tag), Value: aws.String(value)})
		default:
			return nil, status.Error(codes.InvalidArgument, "unsupported BucketClass parameter")
		}
	}
	slices.SortFunc(config.Tags, func(a, b types.Tag) int {
		return strings.Compare(*a.Key, *b.Key)
	})
	return config, nil
}

func validTag(key, value string) bool {
	if key == "" || len(key) > 128 || len(value) > 256 ||
		!tagCharacters.MatchString(key) || !tagCharacters.MatchString(value) {
		return false
	}
	lower := strings.ToLower(key)
	return !strings.HasPrefix(lower, "aws:") && !strings.HasPrefix(lower, "cosi:")
}

type corsRule struct {
	AllowedOrigins []string `json:"allowedOrigins"`
	AllowedMethods []string `json:"allowedMethods"`
	AllowedHeaders []string `json:"allowedHeaders"`
	ExposeHeaders  []string `json:"exposeHeaders"`
	ID             *string  `json:"id"`
	MaxAgeSeconds  *int32   `json:"maxAgeSeconds"`
}

func parseCORSRules(value string) ([]types.CORSRule, error) {
	decoder := json.NewDecoder(strings.NewReader(value))
	decoder.DisallowUnknownFields()
	var rules []corsRule
	if err := decoder.Decode(&rules); err != nil || len(rules) == 0 || len(rules) > 100 {
		return nil, status.Error(codes.InvalidArgument, "corsRules must be a JSON array of 1 to 100 rules with supported fields")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, status.Error(codes.InvalidArgument, "corsRules must contain only one JSON array")
	}

	result := make([]types.CORSRule, 0, len(rules))
	for i := range rules {
		rule := &rules[i]
		if len(rule.AllowedOrigins) == 0 || len(rule.AllowedMethods) == 0 ||
			(rule.AllowedHeaders != nil && len(rule.AllowedHeaders) == 0) ||
			(rule.ExposeHeaders != nil && len(rule.ExposeHeaders) == 0) {
			return nil, status.Error(codes.InvalidArgument, "corsRules lists must not be empty; allowedOrigins and allowedMethods are required")
		}
		if slices.Contains(rule.AllowedOrigins, "") || slices.Contains(rule.AllowedHeaders, "") || slices.Contains(rule.ExposeHeaders, "") {
			return nil, status.Error(codes.InvalidArgument, "corsRules origins and headers must be non-empty strings")
		}
		for _, method := range rule.AllowedMethods {
			switch method {
			case "GET", "PUT", "POST", "DELETE", "HEAD":
			default:
				return nil, status.Error(codes.InvalidArgument, "corsRules contains an unsupported HTTP method")
			}
		}
		if rule.MaxAgeSeconds != nil && *rule.MaxAgeSeconds < 0 {
			return nil, status.Error(codes.InvalidArgument, "corsRules maxAgeSeconds must be non-negative")
		}
		result = append(result, types.CORSRule{
			AllowedOrigins: rule.AllowedOrigins,
			AllowedMethods: rule.AllowedMethods,
			AllowedHeaders: rule.AllowedHeaders,
			ExposeHeaders:  rule.ExposeHeaders,
			ID:             rule.ID,
			MaxAgeSeconds:  rule.MaxAgeSeconds,
		})
	}
	return result, nil
}

func parseAccessOptions(parameters map[string]string) (string, error) {
	if err := validateParametersSize(parameters); err != nil {
		return "", err
	}
	prefix, set := parameters["objectPrefix"]
	if len(parameters) == 0 {
		return "", nil
	}
	if len(parameters) != 1 || !set {
		return "", status.Error(codes.InvalidArgument, "unsupported BucketAccessClass parameter")
	}
	if !versitygw.ValidObjectPrefix(prefix) {
		return "", status.Error(codes.InvalidArgument, "objectPrefix must be a literal directory prefix ending in / without a leading slash, empty or dot segments, or *, ?, $, \\, or %")
	}
	return prefix, nil
}
