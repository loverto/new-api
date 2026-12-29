package siwcrelay

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/pkg/requestpatch"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Exercise the default affinity rule, runtime overrides, finalizer, retry and
// outbound HTTP request. Both external boundaries are in-memory fixtures.
func TestSIWCAffinityRoundTrip(t *testing.T) {
	const body = `{"model":"gpt-test","input":"hello","prompt_cache_key":"thread-test","prompt_cache_options":{"mode":"implicit"},"stream":false}`
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	hints := map[string]string{
		"Session_id": "session-1", "Thread_id": "thread-1",
		"Session-Id": "session-1", "Thread-Id": "thread-1",
		"X-Codex-Turn-State": "opaque-turn", "X-Codex-Window-Id": "window",
		"X-Codex-Parent-Thread-Id": "parent",
	}
	for name, value := range hints {
		c.Request.Header.Set(name, value)
	}
	for _, name := range []string{"Authorization", "Cookie", "ChatGPT-Account-Id", "X-Api-Key", "X-Other", "X-Codex-Turn-Metadata"} {
		c.Request.Header.Set(name, "private-fixture")
	}
	service.GetPreferredChannelByAffinity(c, "gpt-test", "default")
	policy, ok := service.ApplyChannelAffinityOverrideTemplate(c, nil)
	require.True(t, ok)
	info := relaycommon.GenRelayInfoResponses(c, &dto.OpenAIResponsesRequest{Model: "gpt-test"})
	info.RelayMode = relayconstant.RelayModeResponses
	info.ChannelMeta = &relaycommon.ChannelMeta{
		ChannelType: constant.ChannelTypeSIWC, ChannelId: 9, ApiKey: "unused-record",
		ParamOverride: policy, HeadersOverride: map[string]any{
			"*": "", "X-Other": "{api_key}", "Authorization": "wrong", "Host": "example.invalid",
		},
	}
	raw, err := relaycommon.ApplyParamOverrideWithRelayInfo([]byte(body), info)
	require.NoError(t, err)
	a := &Adaptor{}
	raw, err = a.FinalizeResponsesRequest(info, raw)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"prompt_cache_key":"thread-test"`)
	require.Contains(t, string(raw), `"prompt_cache_options":{"mode":"implicit"}`)
	attempts := 0
	token := func(_ context.Context, id int, rejected string) (string, error) {
		require.Equal(t, 9, id)
		if rejected == "" {
			return "first", nil
		}
		require.Equal(t, "first", rejected)
		return "second", nil
	}
	send := func(_ *gin.Context, req *http.Request, _ *relaycommon.RelayInfo) (*http.Response, error) {
		attempts++
		require.Equal(t, "https://api.openai.com/v1/responses", req.URL.String())
		require.Equal(t, http.MethodPost, req.Method)
		require.Len(t, req.Header, len(hints)+3)
		for name, want := range hints {
			require.Equal(t, []string{want}, req.Header.Values(name))
		}
		require.Equal(t, "text/event-stream", req.Header.Get("Accept"))
		require.Equal(t, "application/json", req.Header.Get("Content-Type"))
		sent, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.Equal(t, raw, sent)
		if attempts == 1 {
			require.Equal(t, "Bearer first", req.Header.Get("Authorization"))
			req.Header.Del("X-Codex-Turn-State")
			return &http.Response{StatusCode: 401, Body: http.NoBody}, nil
		}
		require.Equal(t, "Bearer second", req.Header.Get("Authorization"))
		const event = `data: {"type":"response.completed","response":{"id":"test","output":[],"usage":{"input_tokens":8192,"input_tokens_details":{"cached_tokens":7680},"output_tokens":1}}}`
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader(event + "\n\n"))}, nil
	}
	resp, err := a.doRequest(c, info, bytes.NewReader(raw), token, send)
	require.NoError(t, err)
	require.Equal(t, 2, attempts)
	result := resp.(*http.Response)
	defer result.Body.Close()
	var decoded dto.OpenAIResponsesResponse
	require.NoError(t, common.DecodeJson(result.Body, &decoded))
	require.NotNil(t, decoded.Usage)
	require.NotNil(t, decoded.Usage.InputTokensDetails)
	require.Equal(t, 7680, decoded.Usage.InputTokensDetails.CachedTokens)
	require.Equal(t, "opaque-turn", c.Request.Header.Get("X-Codex-Turn-State"))
}

func TestSIWCAffinityRestrictions(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Header.Set("Session_id", "alice")
	c.Request.Header.Set("Thread-Id", "original")
	c.Request.Header.Set("X-Codex-Turn-State", "one")
	c.Request.Header.Add("X-Codex-Turn-State", "two")
	c.Request.Header.Set("X-Codex-Window-Id", "window")
	info := &relaycommon.RelayInfo{
		ChannelMeta: &relaycommon.ChannelMeta{ParamOverride: map[string]any{"operations": []any{}}},
		RuntimeHeadersOverride: map[string]any{
			"session_id": "alice", "thread-id": "{api_key}", "x-codex-turn-state": "one", "x-codex-window-id": "window",
		},
	}
	require.Len(t, inferenceHeaders(c, info), 2, "no runtime policy")
	info.UseRuntimeHeadersOverride = true
	info.RequestPluginHeaders = []requestpatch.Effect{{Remove: []string{"x-CODEX-window-id"}}}
	h := inferenceHeaders(c, info)
	require.Len(t, h, 3)
	require.Equal(t, "alice", h.Get("Session_id"))
	c.Request.Header.Set("Session_id", "bob")
	require.Len(t, inferenceHeaders(c, info), 2, "no stale or substituted values")
	for _, invalid := range []string{"bad\r\nvalue", strings.Repeat("x", 8193)} {
		info.RuntimeHeadersOverride["session_id"] = invalid
		c.Request.Header.Set("Session_id", invalid)
		require.Len(t, inferenceHeaders(c, info), 2)
	}
	info.RuntimeHeadersOverride["session_id"] = "bob"
	c.Request.Header.Set("Session_id", "bob")
	info.IsChannelTest = true
	require.Len(t, inferenceHeaders(c, info), 2)
}
