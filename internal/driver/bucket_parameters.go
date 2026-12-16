package driver

import (
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/aws/aws-sdk-go-v2/aws"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/isac322/versitygw-cosi-driver/internal/versitygw"
)

var tagCharacters = regexp.MustCompile(`^[a-zA-Z0-9 +=._:/@-]*$`)

func parseBucketParameters(parameters map[string]string) (versitygw.BucketConfiguration, error) {
	var config versitygw.BucketConfiguration
	for key, value := range parameters {
		tagKey, isTag := strings.CutPrefix(key, "tag.")
		switch {
		case key == "versioning":
			if value != "Enabled" {
				return config, status.Error(codes.InvalidArgument, "versioning must be Enabled")
			}
			config.Versioning = true
		case key == "corsRules":
			rules, err := parseCORSRules(value)
			if err != nil {
				return config, err
			}
			config.CORSRules = rules
		case isTag:
			tag, err := parseTag(tagKey, value)
			if err != nil {
				return config, err
			}
			if len(config.Tags) == 50 {
				return config, status.Error(codes.InvalidArgument, "a bucket may have at most 50 tags")
			}
			config.Tags = append(config.Tags, tag)
		default:
			return config, status.Errorf(codes.InvalidArgument, "unsupported parameters: %q", key)
		}
	}
	slices.SortFunc(config.Tags, func(a, b s3types.Tag) int {
		return strings.Compare(*a.Key, *b.Key)
	})
	return config, nil
}

func parseTag(key, value string) (s3types.Tag, error) {
	if key == "" || utf16Length(key) > 128 || !tagCharacters.MatchString(key) {
		return s3types.Tag{}, status.Error(codes.InvalidArgument, "tag keys must be 1 to 128 UTF-16 code units and use S3 tag characters")
	}
	lower := strings.ToLower(key)
	if strings.HasPrefix(lower, "aws:") || strings.HasPrefix(lower, "cosi:") {
		return s3types.Tag{}, status.Error(codes.InvalidArgument, "tag keys must not start with aws: or cosi:")
	}
	if utf16Length(value) > 256 || !tagCharacters.MatchString(value) {
		return s3types.Tag{}, status.Error(codes.InvalidArgument, "tag values must be at most 256 UTF-16 code units and use S3 tag characters")
	}
	return s3types.Tag{Key: aws.String(key), Value: aws.String(value)}, nil
}

func utf16Length(value string) int {
	length := 0
	for _, char := range value {
		length += utf16.RuneLen(char)
	}
	return length
}

type corsRuleParameter struct {
	AllowedMethods []string `json:"allowedMethods"`
	AllowedOrigins []string `json:"allowedOrigins"`
	AllowedHeaders []string `json:"allowedHeaders"`
	ExposeHeaders  []string `json:"exposeHeaders"`
	ID             *string  `json:"id"`
	MaxAgeSeconds  *int32   `json:"maxAgeSeconds"`
}

func parseCORSRules(value string) ([]s3types.CORSRule, error) {
	if len(value) > 4096 {
		return nil, status.Error(codes.InvalidArgument, "corsRules must not exceed 4 KiB")
	}
	decoder := json.NewDecoder(strings.NewReader(value))
	decoder.DisallowUnknownFields()
	var input []corsRuleParameter
	if err := decoder.Decode(&input); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid corsRules: %v", err)
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return nil, status.Error(codes.InvalidArgument, "corsRules must contain only one JSON array")
	}
	if len(input) == 0 || len(input) > 100 {
		return nil, status.Error(codes.InvalidArgument, "corsRules must contain 1 to 100 rules")
	}

	rules := make([]s3types.CORSRule, 0, len(input))
	for i := range input {
		rule := &input[i]
		if len(rule.AllowedOrigins) == 0 || slices.Contains(rule.AllowedOrigins, "") || len(rule.AllowedMethods) == 0 {
			return nil, status.Errorf(codes.InvalidArgument, "corsRules[%d] must specify non-empty allowedOrigins and allowedMethods", i)
		}
		for _, method := range rule.AllowedMethods {
			switch method {
			case http.MethodGet, http.MethodPut, http.MethodPost, http.MethodDelete, http.MethodHead:
			default:
				return nil, status.Errorf(codes.InvalidArgument, "corsRules[%d] has an invalid allowed method", i)
			}
		}
		if (rule.AllowedHeaders != nil && len(rule.AllowedHeaders) == 0) || (rule.ExposeHeaders != nil && len(rule.ExposeHeaders) == 0) {
			return nil, status.Errorf(codes.InvalidArgument, "corsRules[%d] header arrays must not be empty when specified", i)
		}
		if rule.MaxAgeSeconds != nil && *rule.MaxAgeSeconds < 0 {
			return nil, status.Errorf(codes.InvalidArgument, "corsRules[%d] maxAgeSeconds must be non-negative", i)
		}
		rules = append(rules, s3types.CORSRule{
			AllowedMethods: rule.AllowedMethods,
			AllowedOrigins: rule.AllowedOrigins,
			AllowedHeaders: rule.AllowedHeaders,
			ExposeHeaders:  rule.ExposeHeaders,
			ID:             rule.ID,
			MaxAgeSeconds:  rule.MaxAgeSeconds,
		})
	}
	return rules, nil
}
