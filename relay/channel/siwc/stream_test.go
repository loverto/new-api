package siwc

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAggregateResponses(t *testing.T) {
	stream := `data: {"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":"one"}}

data: {"type":"response.completed","response":{"id":"resp","output":[],"usage":{"input_tokens":5}}}

`
	b, err := AggregateResponses(strings.NewReader(stream))
	require.NoError(t, err)
	var result map[string]any
	require.NoError(t, common.Unmarshal(b, &result))
	assert.Equal(t, "one", result["output"].([]any)[0].(map[string]any)["id"])
	_, err = AggregateResponses(strings.NewReader("data: {\"type\":\"response.created\"}\n\n"))
	require.Error(t, err)
	_, err = AggregateResponses(strings.NewReader("data: {\"type\":\"response.failed\"}\n\n"))
	require.Error(t, err)
}

func TestSIWCUsageObservations(t *testing.T) {
	reset := time.Now().Unix() + 120
	h := http.Header{
		"X-Codex-Primary-Window-Minutes":   {"10080"},
		"X-Codex-Primary-Used-Percent":     {"100"},
		"X-Codex-Secondary-Window-Minutes": {"300"},
		"X-Codex-Secondary-Used-Percent":   {"12.5"},
		"X-Codex-Secondary-Reset-At":       {strconv.FormatInt(reset, 10)},
		"X-Codex-Credits-Has-Credits":      {"true"},
		"X-Codex-Credits-Unlimited":        {"false"},
		"X-Codex-Credits-Balance":          {"2.75"},
		"X-Codex-Turn-State":               {"keep"},
	}
	observer := NewUsageObserver(35, "fixture")
	observer.ObserveHeaders(&http.Response{StatusCode: http.StatusOK, Header: h})
	assert.Equal(t, http.Header{"X-Codex-Turn-State": {"keep"}}, h)
	assert.True(t, observer.ConsumePrivateEvent(`{"type":"codex.rate_limits","plan_type":"plus"}`))
	now := time.Now().Unix()
	got := NewUsageObserver(35, "fixture").Snapshot(now)
	assert.Equal(t, "plus", got.PlanType)
	assert.Equal(t, &UsageWindow{RemainingPercent: 87.5, ResetAt: reset}, got.FiveHour)
	assert.Equal(t, &UsageWindow{RemainingPercent: 0}, got.Weekly)
	require.NotNil(t, got.Credits)
	require.NotNil(t, got.Credits.Balance)
	assert.Equal(t, 2.75, *got.Credits.Balance)
	assert.Empty(t, NewUsageObserver(36, "fixture").Snapshot(now))
	assert.Empty(t, NewUsageObserver(35, "rotated").Snapshot(now))
	assert.Nil(t, observer.Snapshot(reset).FiveHour)
	assert.NotNil(t, observer.Snapshot(reset).Weekly)
	assert.Empty(t, observer.Snapshot(got.ObservedAt+900))
}

func TestSIWCUsageUnknownIsNotZero(t *testing.T) {
	observer := NewUsageObserver(36, "unknown")
	observer.ObserveHeaders(&http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{
		"X-Codex-Primary-Window-Minutes":   {"300"},
		"X-Codex-Primary-Used-Percent":     {"NaN"},
		"X-Codex-Secondary-Window-Minutes": {"10080"},
		"X-Codex-Secondary-Used-Percent":   {"0", "100"},
	}})
	assert.False(t, observer.ConsumePrivateEvent(`{"type":"response.failed","response":{"error":{"code":"subscription_sharing_usage_limit_exceeded"}}}`))
	for _, event := range []string{
		`{"type":"codex.rate_limits","plan_type":"unrecognized","rate_limits":{"primary":{"window_minutes":300}}}`,
		`{"type":"codex.rate_limits","rate_limits":{"primary":{"window_minutes":60,"used_percent":50},"secondary":{"window_minutes":10080,"used_percent":101}}}`,
		`{"type":"codex.rate_limits","rate_limits":{"primary":{"window_minutes":300,"used_percent":0,"reset_at":1}}}`,
		`{"type":"codex.rate_limits","metered_limit_name":"other","rate_limits":{"primary":{"window_minutes":300,"used_percent":100}}}`,
		`{"type":"codex.rate_limits","credits":{"balance":42}}`,
	} {
		assert.True(t, observer.ConsumePrivateEvent(event))
	}
	assert.Empty(t, observer.Snapshot(time.Now().Unix()))
	assert.True(t, observer.ConsumePrivateEvent(`{"type":"codex.rate_limits","rate_limits":{"secondary":{"window_minutes":300,"used_percent":0}},"credits":{"has_credits":false,"unlimited":false}}`))
	got := observer.Snapshot(time.Now().Unix())
	assert.Equal(t, &UsageWindow{RemainingPercent: 100}, got.FiveHour)
	assert.Nil(t, got.Weekly)
	require.NotNil(t, got.Credits)
	assert.Nil(t, got.Credits.Balance)
}
