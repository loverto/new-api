package siwcrelay

import (
	"net/http"
	"strings"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/gin-gonic/gin"
	"golang.org/x/net/http/httpguts"
)

// Retain only conversation hints selected by the current pass_headers policy.
// Never resolve placeholders, synthesize IDs, or copy one request's state into
// another. The SIWC endpoint owns authentication, account and transport headers.
func inferenceHeaders(c *gin.Context, info *relaycommon.RelayInfo) http.Header {
	out := make(http.Header)
	out.Set("Content-Type", "application/json")
	out.Set("Accept", "text/event-stream")
	if c == nil || c.Request == nil || info == nil || info.ChannelMeta == nil ||
		info.IsChannelTest || !info.UseRuntimeHeadersOverride || len(info.ParamOverride) == 0 {
		return out
	}

	for _, name := range []string{
		"Session_id", "Session-Id", "Thread_id", "Thread-Id",
		"X-Codex-Turn-State", "X-Codex-Window-Id", "X-Codex-Parent-Thread-Id",
	} {
		selected, ok := info.RuntimeHeadersOverride[strings.ToLower(name)].(string)
		if !ok || selected == "" || len(selected) > 8192 || !httpguts.ValidHeaderFieldValue(selected) {
			continue
		}
		values := c.Request.Header.Values(name)
		if len(values) != 1 || strings.TrimSpace(values[0]) != selected || pluginChangedHeader(info, name) {
			continue
		}
		out.Set(name, selected)
	}
	return out
}

// A plugin may have removed or replaced a hint for privacy. Do not restore
// the original value or trust an arbitrary replacement as a client hint.
func pluginChangedHeader(info *relaycommon.RelayInfo, name string) bool {
	for _, effect := range info.RequestPluginHeaders {
		for _, key := range effect.Remove {
			if strings.EqualFold(strings.TrimSpace(key), name) {
				return true
			}
		}
		for key := range effect.Set {
			if strings.EqualFold(strings.TrimSpace(key), name) {
				return true
			}
		}
	}
	return false
}
