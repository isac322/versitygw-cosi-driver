package driver

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestParseBucketTags(t *testing.T) {
	t.Parallel()

	key := strings.Repeat("k", 128)
	value := strings.Repeat("v", 256)
	cfg, err := parseBucketParameters(map[string]string{"tag." + key: value, "tag.a.b": "", "tag.tag.literal": "Az19 +=._:/@-"})
	require.NoError(t, err)
	require.Len(t, cfg.Tags, 3)
	require.Equal(t, "a.b", *cfg.Tags[0].Key)
	require.NotNil(t, cfg.Tags[0].Value)
	require.Empty(t, *cfg.Tags[0].Value)
	require.Equal(t, key, *cfg.Tags[1].Key)
	require.Equal(t, value, *cfg.Tags[1].Value)
	require.Equal(t, "tag.literal", *cfg.Tags[2].Key)

	tags := make(map[string]string, 51)
	for i := range 50 {
		tags["tag."+strconv.Itoa(i)] = ""
	}
	cfg, err = parseBucketParameters(tags)
	require.NoError(t, err)
	require.Len(t, cfg.Tags, 50)
	tags["tag.extra"] = ""
	_, err = parseBucketParameters(tags)
	require.Equal(t, codes.InvalidArgument, status.Code(err))

	for _, tc := range []struct{ key, value string }{
		{"", ""},
		{key + "k", ""},
		{key, value + "v"},
		{"AWs:team", ""},
		{"CoSI:team", ""},
		{"bad,key", ""},
		{"team", "bad\tvalue"},
		{"team", "🌈"},
	} {
		_, err := parseTag(tc.key, tc.value)
		require.Equal(t, codes.InvalidArgument, status.Code(err))
	}
}

func TestUTF16Length(t *testing.T) {
	t.Parallel()

	require.Equal(t, 128, utf16Length(strings.Repeat("🌈", 64)))
	require.Equal(t, 257, utf16Length(strings.Repeat("🌈", 128)+"A"))
	require.Equal(t, 1, utf16Length("한"))
}

func TestParseCORSRules(t *testing.T) {
	t.Parallel()

	const getRule = `{"allowedOrigins":["https://one.test"],"allowedMethods":["GET"]}`
	const postRule = `{"id":"other","allowedOrigins":["*"],"allowedMethods":["PUT","POST","DELETE","HEAD"],"allowedHeaders":["*"],"exposeHeaders":["ETag"],"maxAgeSeconds":0}`
	rules, err := parseCORSRules("[" + getRule + "," + postRule + "]")
	require.NoError(t, err)
	require.Len(t, rules, 2)
	require.Equal(t, []string{"https://one.test"}, rules[0].AllowedOrigins)
	require.Nil(t, rules[0].MaxAgeSeconds)
	require.Equal(t, "other", *rules[1].ID)
	require.Equal(t, int32(0), *rules[1].MaxAgeSeconds)
	require.Equal(t, []string{"*"}, rules[1].AllowedHeaders)
	require.Equal(t, []string{"ETag"}, rules[1].ExposeHeaders)

	for _, input := range []string{
		"", "null", "[]", "[null]", getRule, "[" + getRule + "] []", "[" + getRule + "] garbage",
		`[{"allowedOrigins":["*"],"allowedMethods":["GET"],"allowOrigin":true}]`,
		`[{"allowedOrigins":[],"allowedMethods":["GET"]}]`,
		`[{"allowedOrigins":[""],"allowedMethods":["GET"]}]`,
		`[{"allowedOrigins":["*"],"allowedMethods":[]}]`,
		`[{"allowedOrigins":["*"],"allowedMethods":["OPTIONS"]}]`,
		`[{"allowedOrigins":["*"],"allowedMethods":["get"]}]`,
		`[{"allowedOrigins":["*"],"allowedMethods":["GET"],"maxAgeSeconds":-1}]`,
		`[{"allowedOrigins":["*"],"allowedMethods":["GET"],"maxAgeSeconds":2147483648}]`,
		`[{"allowedOrigins":["*"],"allowedMethods":["GET"],"exposeHeaders":[]}]`,
		`[{"allowedOrigins":["*"],"allowedMethods":["GET"],"allowedHeaders":null}]`,
		`[{"allowedOrigins":["*"],"allowedMethods":["GET"],"exposeHeaders":null}]`,
		`[{"allowedOrigins":["*"],"allowedMethods":["GET"],"id":null}]`,
		`[{"allowedOrigins":["*"],"allowedMethods":["GET"],"maxAgeSeconds":null}]`,
		"[" + strings.Repeat(getRule+",", 100) + getRule + "]",
	} {
		_, err := parseCORSRules(input)
		require.Equal(t, codes.InvalidArgument, status.Code(err), "input length: %d", len(input))
	}
}
