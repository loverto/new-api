package siwcrelay

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relay/channel/siwc"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSIWCUsagePrivateEvents(t *testing.T) {
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })
	for _, kind := range []string{"stream", "buffer"} {
		t.Run(kind, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Request.Header.Set("X-Codex-Secondary-Used-Percent", "90")
			c.Request.Header.Set("X-Codex-Secondary-Window-Minutes", "10080")
			info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 42, ChannelType: constant.ChannelTypeSIWC}}
			info.IsStream = kind == "stream"
			info.RelayMode = relayconstant.RelayModeResponses
			token := func(context.Context, int, string) (string, error) { return kind, nil }
			const private = `{"type":"codex.rate_limits","plan_type":"plus","credits":{"has_credits":true,"unlimited":false,"balance":"27"}}`
			const final = `{"type":"response.completed","response":{"id":"resp_test","output":[],"usage":{"input_tokens":3,"output_tokens":1}}}`
			send := func(_ *gin.Context, req *http.Request, _ *relaycommon.RelayInfo) (*http.Response, error) {
				assert.Empty(t, req.Header.Get("X-Codex-Secondary-Used-Percent"))
				return &http.Response{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Content-Type":                   {"text/plain"},
						"X-Codex-Primary-Window-Minutes": {"300"},
						"X-Codex-Primary-Used-Percent":   {"25"},
					},
					Body: io.NopCloser(strings.NewReader("data: " + private + "\n\ndata: " + final + "\n\ndata: [DONE]\n\n")),
				}, nil
			}
			resp, err := (&Adaptor{}).doRequest(c, info, strings.NewReader("{}"), token, send)
			require.NoError(t, err)
			r := resp.(*http.Response)
			defer r.Body.Close()
			assert.Empty(t, r.Header.Get("X-Codex-Primary-Used-Percent"))
			if info.IsStream {
				var events []string
				helper.StreamScannerHandler(c, r, info, func(data string, _ *helper.StreamResult) {
					events = append(events, data)
				})
				assert.Equal(t, []string{final}, events)
				assert.EqualValues(t, 1, info.ReceivedResponseCount)
			} else {
				body, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				assert.JSONEq(t, `{"id":"resp_test","output":[],"usage":{"input_tokens":3,"output_tokens":1}}`, string(body))
			}
			snapshot := siwc.NewUsageObserver(42, kind).Snapshot(time.Now().Unix())
			assert.Equal(t, "plus", snapshot.PlanType)
			assert.Equal(t, &siwc.UsageWindow{RemainingPercent: 75}, snapshot.FiveHour)
			assert.Nil(t, snapshot.Weekly)
			require.NotNil(t, snapshot.Credits)
			require.NotNil(t, snapshot.Credits.Balance)
			assert.Equal(t, float64(27), *snapshot.Credits.Balance)
		})
	}
}

func TestBufferSIWCResponses(t *testing.T) {
	for _, tt := range []struct {
		name, event string
		status      int
	}{
		{"complete", `{"type":"response.completed","response":{"model":"gpt-test","output":[],"usage":{"input_tokens":7,"output_tokens":3,"total_tokens":10}}}`, http.StatusOK},
		{"plan limit", `{"type":"response.failed","response":{"error":{"code":"subscription_sharing_usage_limit_exceeded","message":"limit reached"}}}`, http.StatusTooManyRequests},
		{"interrupted", `{"type":"response.created","response":{"id":"resp_1"}}`, http.StatusBadGateway},
	} {
		for _, contentType := range []string{"text/event-stream", "text/plain; charset=utf-8"} {
			t.Run(tt.name+"/"+contentType, func(t *testing.T) {
				upstream := &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {contentType}},
					Body:       io.NopCloser(strings.NewReader("data: " + tt.event + "\n\n")),
				}
				normalizeEventStream(upstream)
				resp, err := bufferResponse(upstream)
				require.NoError(t, err)
				defer resp.Body.Close()
				assert.Equal(t, tt.status, resp.StatusCode)
				assert.Equal(t, "application/json", resp.Header.Get("Content-Type"))
				if tt.status == http.StatusOK {
					var result dto.OpenAIResponsesResponse
					require.NoError(t, common.DecodeJson(resp.Body, &result))
					require.NotNil(t, result.Usage)
					assert.Equal(t, 10, int(result.Usage.TotalTokens))
				}
			})
		}
	}
}

func TestNormalizeEventStream(t *testing.T) {
	const created = "data: {\"type\":\"response.created\"}\r\n\r\n"
	for _, tt := range []struct{ contentType, body, want string }{
		{"", "event: response.created\n\n", "text/event-stream"},
		{"", "data: {}\n\n", "text/event-stream"},
		{"", ": ping\n\n", "text/event-stream"},
		{"", "{}", ""},
		{"", "<html>error</html>", ""},
		{"application/json", "data: {}\n\n", "application/json"},
		{"application/json", created, "application/json"},
		{"text/plain", created, "text/event-stream"},
		{"Text/Plain; charset=UTF-8", ": ping\r\n\r\nevent: response.created\r\n" + created, "text/event-stream"},
		{"text/plain", "event: error\n" + created, "text/plain"},
		{"text/plain", ": ping\n\n", "text/plain"},
		{"text/plain", "data: {}\n\n", "text/plain"},
		{"text/plain", "data: ordinary text\n\n", "text/plain"},
		{"text/plain", "data: {\"type\":\"unrelated\"}\n\n", "text/plain"},
		{"text/plain", "<html>error</html>\n", "text/plain"},
		{"text/plain", ":" + strings.Repeat("x", 64<<10) + "\n" + created, "text/plain"},
	} {
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(iotest.OneByteReader(strings.NewReader(tt.body))),
		}
		if tt.contentType != "" {
			resp.Header.Set("Content-Type", tt.contentType)
		}
		normalizeEventStream(resp)
		assert.Equal(t, tt.want, resp.Header.Get("Content-Type"))
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.Equal(t, tt.body, string(body))
		require.NoError(t, resp.Body.Close())
	}
}
