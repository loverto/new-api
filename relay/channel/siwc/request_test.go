package siwc

import (
	"crypto/sha256"
	"encoding/base64"
	"net/url"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAuthorizationPKCE(t *testing.T) {
	a, err := NewAuthorization("https://auth.openai.com/authorize", "http://localhost:8080/callback", "host-id", "My Agent")
	require.NoError(t, err)
	u, err := url.Parse(a.URL)
	require.NoError(t, err)
	q := u.Query()
	hash := sha256.Sum256([]byte(a.Verifier))
	assert.Equal(t, base64.RawURLEncoding.EncodeToString(hash[:]), q.Get("code_challenge"))
	assert.Equal(t, a.State, q.Get("state"))
	assert.Equal(t, a.Nonce, q.Get("nonce"))
	assert.NotEqual(t, a.State, a.Nonce)
}
func TestNormalizeResponses(t *testing.T) {
	b, stream, err := NormalizeResponses([]byte(`{"input":"hello","store":true,"stream":false,"temperature":0}`))
	require.NoError(t, err)
	assert.False(t, stream)
	var result map[string]any
	require.NoError(t, common.Unmarshal(b, &result))
	assert.Equal(t, true, result["stream"])
	assert.Equal(t, false, result["store"])
	assert.NotContains(t, result, "temperature")
	assert.Equal(t, "hello", result["input"].([]any)[0].(map[string]any)["content"])
	_, _, err = NormalizeResponses([]byte(`{"previous_response_id":"old"}`))
	require.Error(t, err)
}

func TestSIWCCachePrefix(t *testing.T) {
	const schema = `{"type":"object","properties":{"z":{"type":"integer","maximum":9007199254740993},"a":{"type":"string"}}}`
	const input = `[{"role":"system","content":[{"type":"input_text","text":"stable","prompt_cache_breakpoint":{"mode":"explicit"}}]},{"type":"function_call_output","call_id":"c1","output":"system"},{"type":"message","role":"system","content":"also stable"},{"role":"user","content":"hello"}]`
	const options = `{"ttl":"30m","mode":"implicit"}`
	const prefix = `{"model":"gpt-test","tools":[{"name":"fixture","parameters":` + schema + `}],"prompt_cache_key":"thread-A","prompt_cache_options":` + options + `,"input":` + input
	raw := prefix + `,"store":true,"stream":true,"prompt_cache_retention":"24h","metadata":{"a":2}}`
	out, stream, err := NormalizeResponses([]byte(raw))
	require.NoError(t, err)
	require.True(t, stream)
	for _, part := range []string{
		schema, strings.ReplaceAll(input, `"role":"system"`, `"role":"developer"`),
		`"prompt_cache_key":"thread-A"`, `"prompt_cache_options":` + options,
		`"store":false`, `"stream":true`,
	} {
		require.Contains(t, string(out), part)
	}
	require.NotContains(t, string(out), "prompt_cache_retention")
	require.NotContains(t, string(out), `"metadata"`)
	again, _, err := NormalizeResponses(out)
	require.NoError(t, err)
	require.Equal(t, string(out), string(again))
}

func TestSIWCStatelessGuards(t *testing.T) {
	for _, raw := range []string{
		`null`, `[]`, `{`, `{"stream":"true"}`, `{"stream":false,"stream":true}`,
		`{"store":false,"store":true}`, `{"conversation":{"id":"example"}}`,
		`{"previous_response_id":"id"}`, `{"background":true}`,
	} {
		_, _, err := NormalizeResponses([]byte(raw))
		require.Error(t, err, raw)
	}
	out, stream, err := NormalizeResponses([]byte(`{"input":"test","stream":null,"background":false,"conversation":null,"previous_response_id":""}`))
	require.NoError(t, err)
	require.False(t, stream)
	require.JSONEq(t, `{"input":[{"role":"user","content":"test"}],"store":false,"stream":true}`, string(out))
}
