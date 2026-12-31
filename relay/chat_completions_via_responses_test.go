package relay

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/pkg/requestpatch"
	"github.com/QuantumNous/new-api/relay/channel"
	"github.com/QuantumNous/new-api/relay/channel/deepseek"
	openaichannel "github.com/QuantumNous/new-api/relay/channel/openai"
	"github.com/QuantumNous/new-api/relay/channel/siwc"
	"github.com/QuantumNous/new-api/relay/channel/siwcrelay"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	relaytypes "github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	hosttypes "github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Use the actual converters and finalizers, stopping before the transport.
type chatResponsesCapture struct {
	channel.Adaptor
	channel.ResponsesRequestFinalizer
	body  []byte
	reply *http.Response
}

func (a *chatResponsesCapture) DoRequest(_ *gin.Context, _ *relaycommon.RelayInfo, body io.Reader) (any, error) {
	data, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	a.body = data
	if a.reply != nil {
		return a.reply, nil
	}
	return nil, errors.New("stop after request capture")
}

const chatCacheFixturePolicy = `{"enabled":true,"all_channels":false,"channel_ids":[71],"model_patterns":["^gpt-6-test$"],"workbuddy_cache":{"mode":"preserve","user_agent_contains":"workbuddy"}}`

func chatCacheFixture(t *testing.T, policy string) (*gin.Context, *relaycommon.RelayInfo, *chatResponsesCapture) {
	t.Helper()
	const key = "global.chat_completions_to_responses_policy"
	common.OptionMapRWMutex.Lock()
	if common.OptionMap == nil {
		common.OptionMap = make(map[string]string)
	}
	old, present := common.OptionMap[key]
	common.OptionMap[key] = policy
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() {
		common.OptionMapRWMutex.Lock()
		defer common.OptionMapRWMutex.Unlock()
		if present {
			common.OptionMap[key] = old
		} else {
			delete(common.OptionMap, key)
		}
	})
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	c.Request.Header.Set("User-Agent", "WorkBuddy/fixture")
	c.Set(common.RequestIdKey, "fixture")
	info := &relaycommon.RelayInfo{
		RelayMode:              relayconstant.RelayModeChatCompletions,
		RequestURLPath:         "/v1/chat/completions",
		RelayFormat:            relaytypes.RelayFormatOpenAI,
		RequestConversionChain: []relaytypes.RelayFormat{relaytypes.RelayFormatOpenAI},
		OriginModelName:        "gpt-6-test",
		TokenId:                31,
		UserId:                 41,
		DisablePing:            true,
		ShouldIncludeUsage:     true,
		ChannelMeta: &relaycommon.ChannelMeta{
			ChannelType:       constant.ChannelTypeNewAPI,
			ChannelId:         71,
			UpstreamModelName: "gpt-6-test",
		},
	}
	adaptor := GetAdaptor(constant.APITypeNewAPI)
	adaptor.Init(info)
	return c, info, &chatResponsesCapture{Adaptor: adaptor}
}

func TestWorkBuddyCacheIsolation(t *testing.T) {
	const policy = chatCacheFixturePolicy
	for _, tc := range []struct {
		name, rule, path, ua, model string
		channelType, id             int
	}{
		{"missing", `{}`, "/v1/chat/completions", "workbuddy", "gpt-6-test", 60, 71},
		{"off", strings.Replace(policy, "preserve", "off", 1), "/v1/chat/completions", "workbuddy", "gpt-6-test", 60, 71},
		{"all", strings.Replace(policy, "false", "true", 1), "/v1/chat/completions", "workbuddy", "gpt-6-test", 60, 71},
		{"type-only", strings.Replace(policy, `"channel_ids":[71]`, `"channel_types":[60]`, 1), "/v1/chat/completions", "workbuddy", "gpt-6-test", 60, 71},
		{"other-id", policy, "/v1/chat/completions", "workbuddy", "gpt-6-test", 60, 72},
		{"native", policy, "/v1/responses", "workbuddy", "gpt-6-test", 60, 71},
		{"claude", policy, "/v1/messages", "workbuddy", "gpt-6-test", 60, 71},
		{"other-client", policy, "/v1/chat/completions", "other", "gpt-6-test", 60, 71},
		{"model", policy, "/v1/chat/completions", "workbuddy", "other", 60, 71},
		{"siwc", policy, "/v1/chat/completions", "workbuddy", "gpt-6-test", constant.ChannelTypeSIWC, 71},
		{"codex", policy, "/v1/chat/completions", "workbuddy", "gpt-6-test", constant.ChannelTypeCodex, 71},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, info, _ := chatCacheFixture(t, tc.rule)
			c.Request.URL.Path = tc.path
			c.Request.Header.Set("User-Agent", tc.ua)
			info.ChannelType, info.ChannelId = tc.channelType, tc.id
			assert.Empty(t, service.SelectChatCachePolicy(c, info, tc.model).Mode)
		})
	}
}

func TestWorkBuddyConversationKey(t *testing.T) {
	policy := strings.Replace(chatCacheFixturePolicy, `"mode":"preserve"`, `"mode":"preserve","derive_conversation_key":true`, 1)
	const conversation = "synthetic-task-A"
	const header = "X-Conversation-Id"
	const model = "gpt-6-test"
	const base = `{"role":"system","content":"  stable  "},{"role":"user","content":"first"}`
	const next = base + `,{"role":"assistant","content":"ok"},{"role":"user","content":"next"}`
	const response = `{"id":"resp_fixture","object":"response","status":"completed","model":"gpt-6-test","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":4096,"output_tokens":2,"total_tokens":4098,"input_tokens_details":{"cached_tokens":3072}}}`
	// Run the real Chat conversion, then present the exact bytes to a second
	// Responses ingress, including the default affinity rule and SIWC finalizer.
	// Both HTTP boundaries are in-memory fixtures; no provider request.
	run := func(messages, id, clientKey string, stream bool) string {
		t.Helper()
		c, info, capture := chatCacheFixture(t, policy)
		c.Request.Header.Set(header, id)
		c.Request.Header.Set("User-Agent", "desktop WoRkBuDdY/fixture")
		info.IsStream = stream
		var chat dto.GeneralOpenAIRequest
		require.NoError(t, common.UnmarshalJsonStr(`{"model":"gpt-6-test","messages":[`+messages+`],"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}]}`, &chat))
		chat.Stream, chat.PromptCacheKey = &stream, clientKey
		contentType, body := "application/json", response
		if stream {
			contentType = "text/event-stream"
			body = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\ndata: {\"type\":\"response.completed\",\"response\":" + response + "}\n\ndata: [DONE]\n\n"
		}
		capture.reply = &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(body))}
		usage, apiErr := textRequestViaResponses(c, info, capture, &chat)
		require.Nil(t, apiErr)
		require.NotNil(t, usage)
		assert.Equal(t, 3072, usage.PromptTokensDetails.CachedTokens)
		assert.Equal(t, clientKey, chat.PromptCacheKey)
		assert.Equal(t, id, c.Request.Header.Get(header))
		headers := make(http.Header)
		require.NoError(t, capture.SetupRequestHeader(c, &headers, info))
		out := &http.Request{Header: headers}
		require.NoError(t, channel.ApplyHeaderOverride(info, c, out))
		assert.Empty(t, out.Header.Get(header))

		cloud, _ := gin.CreateTestContext(httptest.NewRecorder())
		cloud.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(capture.body)))
		cloud.Request.Header.Set("Content-Type", "application/json")
		t.Cleanup(func() { common.CleanupBodyStorage(cloud) })
		service.GetPreferredChannelByAffinity(cloud, model, "default")
		override, matched := service.ApplyChannelAffinityOverrideTemplate(cloud, nil)
		require.True(t, matched, "the next hop must see a routable key")
		common.SetContextKey(cloud, constant.ContextKeyOriginalModel, model)
		common.SetContextKey(cloud, constant.ContextKeyChannelType, constant.ChannelTypeSIWC)
		common.SetContextKey(cloud, constant.ContextKeyChannelParamOverride, override)
		var req dto.OpenAIResponsesRequest
		require.NoError(t, common.Unmarshal(capture.body, &req))
		upstream := relaycommon.GenRelayInfoResponses(cloud, &req)
		_, wire, closer, apiErr := PrepareResponsesRequest(cloud, upstream, &req)
		require.Nil(t, apiErr)
		defer closer.Close()
		final, err := io.ReadAll(wire)
		require.NoError(t, err)
		key := ojson.GetBytes(final, "prompt_cache_key").Str
		require.NotEmpty(t, key)
		assert.True(t, key == ojson.GetBytes(capture.body, "prompt_cache_key").Str)
		assert.False(t, strings.Contains(string(final), id))
		assert.Equal(t, "developer", ojson.GetBytes(final, "input.0.role").Str)
		assert.Equal(t, "  stable  ", ojson.GetBytes(final, "input.0.content").Str)
		assert.Equal(t, "lookup", ojson.GetBytes(final, "tools.0.name").Str)
		assert.False(t, ojson.GetBytes(final, "prompt_cache_options").Exists())
		return key
	}
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })
	before := service.GetChatCacheStats().Preserve
	first := run(base, conversation, "", false)
	other := run(base, "synthetic-task-B", "", true)
	second := run(next, conversation, "", true)
	assert.True(t, first == second && first != other)
	assert.LessOrEqual(t, len(first), 64)
	assert.Equal(t, "caller-key", run(next, conversation, "caller-key", false))
	after := service.GetChatCacheStats().Preserve
	assert.Equal(t, int64(4), after.Keyed-before.Keyed)
	assert.Equal(t, int64(3), after.Derived-before.Derived)
	assert.Equal(t, int64(3), after.DerivedMeasured-before.DerivedMeasured)
	assert.Equal(t, int64(12288), after.DerivedInputTokens-before.DerivedInputTokens)
	assert.Equal(t, int64(9216), after.DerivedCachedTokens-before.DerivedCachedTokens)
	assert.Equal(t, int64(1), after.Extended-before.Extended)
	summary, err := common.Marshal(after)
	require.NoError(t, err)
	assert.False(t, strings.Contains(string(summary), first) || strings.Contains(string(summary), conversation))
}

// A body-only capture cannot detect a missing Responses routing header.
// Use the real New API transport and feed the wire request to SIWC's
// standard affinity template, not a hand-built pass_headers override.
func TestWorkBuddySessionAffinity(t *testing.T) {
	service.InitHttpClient()
	type wireRequest struct {
		path    string
		headers http.Header
		body    []byte
	}
	requests := make(chan wireRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		requests <- wireRequest{r.URL.Path, r.Header.Clone(), body}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"resp_fixture","object":"response","status":"completed","model":"gpt-6-test","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":4096,"output_tokens":2,"total_tokens":4098,"input_tokens_details":{"cached_tokens":0}}}`)
	}))
	defer server.Close()

	policy := strings.Replace(chatCacheFixturePolicy, `"mode":"preserve"`, `"mode":"preserve","derive_conversation_key":true`, 1)
	const model = "gpt-6-test"
	const id = "synthetic-conversation"
	// Reuse one adaptor to catch leaking the first hint into other requests.
	adaptor := GetAdaptor(constant.APITypeNewAPI)
	var firstKey string
	for _, scenario := range []string{
		"first", "client-key", "disabled", "observe", "conflicting-session", "conflicting-thread",
		"plugin-removal", "plugin-set", "channel-session", "channel-alias", "follow-up", "other-user",
	} {
		t.Run(scenario, func(t *testing.T) {
			rule := policy
			if scenario == "disabled" {
				rule = chatCacheFixturePolicy
			} else if scenario == "observe" {
				rule = strings.Replace(policy, "preserve", "observe", 1)
			}
			c, info, _ := chatCacheFixture(t, rule)
			c.Request.Header.Set("Content-Type", "application/json")
			c.Request.Header.Set("X-Conversation-Id", id)
			info.ChannelBaseUrl = server.URL
			chat := &dto.GeneralOpenAIRequest{Model: model, Messages: []dto.Message{
				{Role: "system", Content: "  stable  "}, {Role: "user", Content: "first"},
			}}
			var wantHeader string
			switch scenario {
			case "client-key":
				chat.PromptCacheKey = "existing"
			case "conflicting-session":
				c.Request.Header.Set("Session-Id", "caller")
			case "conflicting-thread":
				c.Request.Header.Set("Thread_id", "other")
			case "plugin-removal":
				info.RequestPluginHeaders = []requestpatch.Effect{{Remove: []string{"Session_id"}}}
			case "plugin-set":
				wantHeader = "from-plugin"
				info.RequestPluginHeaders = []requestpatch.Effect{{Set: map[string]string{"Session-Id": wantHeader}}}
			case "channel-session":
				wantHeader = "from-policy"
				info.HeadersOverride = map[string]any{"SESSION-ID": wantHeader}
			case "channel-alias":
				info.HeadersOverride = map[string]any{"session_id": "from-policy"}
			case "follow-up":
				chat.Messages = append(chat.Messages, dto.Message{Role: "assistant", Content: "ok"}, dto.Message{Role: "user", Content: "next"})
				info.HeadersOverride = map[string]any{"X-Fixture": "preserved"}
			case "other-user":
				info.UserId++
			}
			adaptor.Init(info)
			_, apiErr := textRequestViaResponses(c, info, adaptor, chat)
			require.Nil(t, apiErr)
			wire := <-requests
			require.Equal(t, "/v1/responses", wire.path)
			assert.Empty(t, wire.headers.Values("X-Conversation-Id"))
			assert.Empty(t, wire.headers.Values("Thread-Id"))
			assert.Empty(t, wire.headers.Values("Thread_id"))
			assert.False(t, strings.Contains(string(wire.body), id))
			assert.False(t, info.UseRuntimeHeadersOverride)
			assert.Empty(t, info.RuntimeHeadersOverride)
			key := ojson.GetBytes(wire.body, "prompt_cache_key").Str
			switch scenario {
			case "client-key":
				assert.Equal(t, "existing", key)
			case "disabled", "observe":
				assert.Empty(t, key)
			default:
				require.NotEmpty(t, key)
				assert.NotEqual(t, id, key)
			}
			if scenario == "channel-alias" {
				assert.Equal(t, []string{"from-policy"}, wire.headers.Values("Session_id"))
			} else {
				assert.Empty(t, wire.headers.Values("Session_id"))
			}
			switch scenario {
			case "first":
				firstKey = key
			case "follow-up":
				assert.Equal(t, "preserved", wire.headers.Get("X-Fixture"))
				assert.True(t, firstKey == key)
			case "other-user":
				assert.True(t, firstKey != key)
			default:
				assert.Equal(t, wantHeader, wire.headers.Get("Session-Id"))
				return
			}
			assert.Empty(t, c.Request.Header.Values("Session-Id"))
			require.Len(t, wire.headers.Values("Session-Id"), 1)
			require.True(t, wire.headers.Get("Session-Id") == key)
			cloud, _ := gin.CreateTestContext(httptest.NewRecorder())
			cloud.Request = httptest.NewRequest(http.MethodPost, wire.path, strings.NewReader(string(wire.body)))
			cloud.Request.Header = wire.headers
			defer common.CleanupBodyStorage(cloud)
			service.GetPreferredChannelByAffinity(cloud, model, "default")
			override, matched := service.ApplyChannelAffinityOverrideTemplate(cloud, nil)
			require.True(t, matched)
			common.SetContextKey(cloud, constant.ContextKeyOriginalModel, model)
			common.SetContextKey(cloud, constant.ContextKeyChannelType, constant.ChannelTypeSIWC)
			common.SetContextKey(cloud, constant.ContextKeyChannelParamOverride, override)
			var req dto.OpenAIResponsesRequest
			require.NoError(t, common.Unmarshal(wire.body, &req))
			upstream := relaycommon.GenRelayInfoResponses(cloud, &req)
			_, body, closer, apiErr := PrepareResponsesRequest(cloud, upstream, &req)
			require.Nil(t, apiErr)
			defer closer.Close()
			final, err := io.ReadAll(body)
			require.NoError(t, err)
			assert.True(t, upstream.UseRuntimeHeadersOverride && upstream.RuntimeHeadersOverride["session-id"] == key)
			assert.True(t, ojson.GetBytes(final, "prompt_cache_key").Str == key)
			assert.Equal(t, "developer", ojson.GetBytes(final, "input.0.role").Str)
			assert.Equal(t, "  stable  ", ojson.GetBytes(final, "input.0.content").Str)
			assert.False(t, ojson.GetBytes(final, "prompt_cache_options").Exists())
		})
	}
}

func TestWorkBuddyConversationIsolation(t *testing.T) {
	policy := strings.Replace(chatCacheFixturePolicy, `"mode":"preserve"`, `"mode":"preserve","derive_conversation_key":true`, 1)
	const header = "X-Conversation-Id"
	const id = "synthetic-task"
	c, info, _ := chatCacheFixture(t, policy)
	c.Request.Header.Set(header, id)
	key := workBuddyConversationKey(c, info, info.OriginModelName)
	require.NotEmpty(t, key)
	for _, field := range []string{"channel", "user", "token", "group", "origin", "outgoing"} {
		t.Run(field, func(t *testing.T) {
			ctx, attempt, _ := chatCacheFixture(t, policy)
			ctx.Request.Header.Set(header, id)
			switch field {
			case "channel":
				attempt.ChannelId++
			case "user":
				attempt.UserId++
			case "token":
				attempt.TokenId++
			case "group":
				attempt.UsingGroup = "another"
			case "origin":
				attempt.OriginModelName = "gpt-other"
			case "outgoing":
				attempt.UpstreamModelName = "gpt-other"
			}
			other := workBuddyConversationKey(ctx, attempt, attempt.UpstreamModelName)
			assert.True(t, other != "" && other != key)
		})
	}
	for _, scenario := range []string{
		"default", "off", "observe", "blank-filter-other-client", "missing", "duplicate", "joined",
		"oversize", "space", "placeholder", "user", "token", "test", "passthrough", "native", "override",
		"plugin-remove", "plugin-set", "plugin-removed-key", "ambiguous-agent", "other-channel",
		"header-override", "header-pass", "header-alias", "truncated", "non-ascii",
	} {
		t.Run(scenario, func(t *testing.T) {
			rule := policy
			switch scenario {
			case "default":
				rule = chatCacheFixturePolicy
			case "off", "observe":
				rule = strings.Replace(policy, "preserve", scenario, 1)
			case "blank-filter-other-client":
				rule = strings.Replace(policy, `"workbuddy"`, `""`, 1)
			}
			ctx, attempt, capture := chatCacheFixture(t, rule)
			h := ctx.Request.Header
			h.Set(header, id)
			switch scenario {
			case "blank-filter-other-client":
				h.Set("User-Agent", "Other")
			case "missing":
				h.Del(header)
			case "duplicate":
				h.Add(header, id)
			case "ambiguous-agent":
				h.Add("User-Agent", "Other")
			case "other-channel":
				attempt.ChannelId++
			case "non-ascii":
				h.Set(header, "tâsk")
			case "joined":
				h.Set(header, "a,b")
			case "oversize":
				h.Set(header, strings.Repeat("x", 257))
			case "space":
				h.Set(header, "a b")
			case "placeholder":
				h.Set(header, "null")
			case "user":
				attempt.UserId = 0
			case "token":
				attempt.TokenId = 0
			case "test":
				attempt.IsChannelTest = true
			case "passthrough":
				attempt.ChannelSetting.PassThroughBodyEnabled = true
			case "native":
				ctx.Request.URL.Path = "/v1/responses"
			case "override":
				attempt.ParamOverride = map[string]any{"operations": []any{map[string]any{"mode": "delete", "path": "prompt_cache_key"}}}
			case "plugin-remove":
				attempt.RequestPluginHeaders = []requestpatch.Effect{{Remove: []string{"x-conversation-id"}}}
			case "plugin-set":
				attempt.RequestPluginHeaders = []requestpatch.Effect{{Set: map[string]string{header: "changed"}}}
			case "plugin-removed-key":
				attempt.RequestPluginRecord = []relaycommon.RequestPluginRecord{{Changes: []relaycommon.RequestPluginChange{{Op: "remove", Path: "prompt_cache_key"}}}}
			case "header-override":
				attempt.HeadersOverride = map[string]any{header: "changed"}
			case "header-pass":
				attempt.HeadersOverride = map[string]any{"*": ""}
			case "header-alias":
				attempt.HeadersOverride = map[string]any{"X-Other": "{client_header:x-conversation-id}"}
			case "truncated":
				attempt.RequestPluginRecord = []relaycommon.RequestPluginRecord{{Truncated: 1}}
			}
			chat := &dto.GeneralOpenAIRequest{Model: "gpt-6-test", Messages: []dto.Message{{Role: "user", Content: "hello"}}}
			_, apiErr := textRequestViaResponses(ctx, attempt, capture, chat)
			require.NotNil(t, apiErr) // intentional stop at capture
			require.NotEmpty(t, capture.body)
			assert.False(t, ojson.GetBytes(capture.body, "prompt_cache_key").Exists())
		})
	}
}

func TestWorkBuddyCacheRounds(t *testing.T) {
	const schema = `{"type":"object","properties":{"z":{"type":"integer","maximum":9007199254740993},"a":{"type":"string"}}}`
	const tools = `[{"type":"function","function":{"name":"lookup","parameters":` + schema + `,"strict":false}},{"type":"function","function":{"name":"apply","parameters":{"type":"object"}}}]`
	const base = `{"role":"system","content":"  stable  "},{"role":"user","content":"question"}`
	const next = base + `,{"role":"assistant","content":"checking","tool_calls":[{"id":"f1","type":"function","function":{"name":"lookup","arguments":"{}"}}]},{"role":"tool","tool_call_id":"f1","content":"result"},{"role":"developer","content":"later update"},{"role":"user","content":"next"}`
	run := func(mode, messages string, stream bool) dto.OpenAIResponsesRequest {
		t.Helper()
		c, info, capture := chatCacheFixture(t, strings.Replace(chatCacheFixturePolicy, "preserve", mode, 1))
		var chat dto.GeneralOpenAIRequest
		require.NoError(t, common.UnmarshalJsonStr(`{"model":"gpt-6-test","tools":`+tools+`,"parallel_tool_calls":false,"messages":[`+messages+`],"prompt_cache_options":{"mode":"implicit","ttl":"30m"}}`, &chat))
		chat.Stream, info.IsStream = &stream, stream
		const response = `{"id":"resp_fixture","object":"response","status":"completed","model":"gpt-6-test","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":2048,"output_tokens":2,"total_tokens":2050,"input_tokens_details":{"cached_tokens":1536,"cache_write_tokens":1024}}}`
		contentType, body := "application/json", response
		if stream {
			contentType = "text/event-stream"
			body = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\ndata: {\"type\":\"response.completed\",\"response\":" + response + "}\n\ndata: [DONE]\n\n"
		}
		capture.reply = &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{contentType}}, Body: io.NopCloser(strings.NewReader(body))}
		usage, apiErr := textRequestViaResponses(c, info, capture, &chat)
		require.Nil(t, apiErr)
		require.NotNil(t, usage)
		require.NotNil(t, usage.BillingUsage)
		assert.Equal(t, 2050, usage.TotalTokens)
		assert.Equal(t, 1536, usage.PromptTokensDetails.CachedTokens)
		assert.Equal(t, 1024, usage.PromptTokensDetails.CacheWriteTokens)
		assert.False(t, info.ConvOptions().PreserveChatCachePrefix)
		assert.Equal(t, "/v1/chat/completions", info.RequestURLPath)
		assert.Equal(t, []relaytypes.RelayFormat{relaytypes.RelayFormatOpenAI, relaytypes.RelayFormatOpenAIResponses}, info.RequestConversionChain)
		final, _, err := siwc.NormalizeResponses(capture.body)
		require.NoError(t, err)
		var sent dto.OpenAIResponsesRequest
		require.NoError(t, common.Unmarshal(final, &sent))
		assert.Empty(t, sent.PromptCacheKey)
		assert.Contains(t, string(sent.Tools), schema)
		assert.Equal(t, "lookup", ojson.GetBytes(sent.Tools, "0.name").Str)
		assert.Equal(t, "apply", ojson.GetBytes(sent.Tools, "1.name").Str)
		assert.Equal(t, "false", string(sent.ParallelToolCalls))
		return sent
	}
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })
	before := service.GetChatCacheStats()
	off := run("off", next, false)
	observe := run("observe", next, false)
	assert.Equal(t, off, observe)
	assert.JSONEq(t, `"stable\n\nlater update"`, string(observe.Instructions))
	assert.Empty(t, observe.PromptCacheOptions)
	first := run("preserve", base, false)
	second := run("preserve", next, true)
	assert.Empty(t, second.Instructions)
	assert.JSONEq(t, `{"mode":"implicit","ttl":"30m"}`, string(second.PromptCacheOptions))
	assert.Equal(t, string(first.Tools), string(second.Tools))
	assert.Equal(t, string(off.Tools), string(second.Tools))
	assert.True(t, strings.HasPrefix(string(second.Input), strings.TrimSuffix(string(first.Input), "]")+","), "previous messages must remain a byte-identical prefix")
	assert.JSONEq(t, `[
		{"role":"developer","content":"  stable  "},{"role":"user","content":"question"},
		{"role":"assistant","content":"checking"},{"type":"function_call","call_id":"f1","name":"lookup","arguments":"{}"},
		{"type":"function_call_output","call_id":"f1","output":"result"},
		{"role":"developer","content":"later update"},{"role":"user","content":"next"}
	]`, string(second.Input))
	after := service.GetChatCacheStats()
	assert.Equal(t, int64(1), after.Observe.Requests-before.Observe.Requests)
	assert.Equal(t, int64(2), after.Preserve.Measured-before.Preserve.Measured)
	assert.Equal(t, int64(4096), after.Preserve.InputTokens-before.Preserve.InputTokens)
	assert.Equal(t, int64(3072), after.Preserve.CachedTokens-before.Preserve.CachedTokens)
	assert.Equal(t, int64(2048), after.Preserve.CacheWriteTokens-before.Preserve.CacheWriteTokens)
	assert.Equal(t, int64(1), after.Preserve.Extended-before.Preserve.Extended)
}

func TestWorkBuddyCacheBreakpoints(t *testing.T) {
	long := strings.Repeat(" word", 1152)
	for _, tc := range []struct {
		name, text, options string
		optIn, remove, want bool
	}{
		{"default", long, "", false, false, false},
		{"short", "short", "", true, false, false},
		{"long", long, "", true, false, true},
		{"client-options", long, `{"mode":"implicit"}`, true, false, false},
		{"respect-override", long, `{"mode":"implicit"}`, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := chatCacheFixturePolicy
			if tc.optIn {
				policy = strings.Replace(policy, `"mode":"preserve"`, `"mode":"preserve","developer_breakpoint":true`, 1)
			}
			c, info, capture := chatCacheFixture(t, policy)
			if tc.remove {
				info.ParamOverride = map[string]any{"operations": []any{
					map[string]any{"mode": "delete", "path": "prompt_cache_options"},
					map[string]any{"mode": "delete", "path": "prompt_cache_key"},
				}}
			}
			chat := &dto.GeneralOpenAIRequest{
				Model: "gpt-6-test", Messages: []dto.Message{{Role: "developer", Content: tc.text}, {Role: "user", Content: "hello"}},
				PromptCacheKey: "fixture", PromptCacheOptions: json.RawMessage(tc.options),
			}
			_, apiErr := textRequestViaResponses(c, info, capture, chat)
			require.NotNil(t, apiErr)
			require.NotEmpty(t, capture.body)
			assert.Equal(t, tc.text, chat.Messages[0].Content)
			assert.Equal(t, tc.want, ojson.GetBytes(capture.body, "input.0.content.0.prompt_cache_breakpoint.mode").Str == "explicit")
			assert.Equal(t, !tc.remove, ojson.GetBytes(capture.body, "prompt_cache_key").Str == "fixture")
			assert.Equal(t, tc.options != "" && !tc.remove, ojson.GetBytes(capture.body, "prompt_cache_options").Exists())
		})
	}
}

func TestChatResponsesFinalizesSIWCOnly(t *testing.T) {
	for _, tc := range []struct {
		model       string
		channelType int
		adaptor     channel.Adaptor
	}{
		{"deepseek-flash", constant.ChannelTypeDeepSeek, &deepseek.Adaptor{}},
		{"gpt-test", constant.ChannelTypeSIWC, &siwcrelay.Adaptor{}},
	} {
		t.Run(tc.model, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			info := &relaycommon.RelayInfo{
				OriginModelName: tc.model,
				RelayMode:       relayconstant.RelayModeChatCompletions,
				RequestURLPath:  "/v1/chat/completions",
				RelayFormat:     relaytypes.RelayFormatOpenAI,
				ChannelMeta: &relaycommon.ChannelMeta{
					ChannelType:       tc.channelType,
					UpstreamModelName: tc.model,
				},
			}
			var request dto.OpenAIResponsesRequest
			require.NoError(t, common.UnmarshalJsonStr(`{"reasoning":{"effort":"high"},"input":[{"type":"function_call","call_id":"c1","name":"fixture","arguments":"{}"}]}`, &request))
			request.Model = tc.model
			finalizer, ok := tc.adaptor.(channel.ResponsesRequestFinalizer)
			require.True(t, ok)
			capture := &chatResponsesCapture{Adaptor: tc.adaptor, ResponsesRequestFinalizer: finalizer}
			_, apiErr := relayResponsesRequest(c, info, capture, &request, true, "", "")
			require.NotNil(t, apiErr)
			require.NotEmpty(t, capture.body)
			var sent struct {
				Input []struct {
					Type string `json:"type"`
				} `json:"input"`
				Stream *bool `json:"stream"`
				Store  *bool `json:"store"`
			}
			require.NoError(t, common.Unmarshal(capture.body, &sent))
			require.Len(t, sent.Input, 1, "Chat conversion must not insert DeepSeek reasoning items")
			assert.Equal(t, "function_call", sent.Input[0].Type)
			if tc.channelType == constant.ChannelTypeSIWC {
				require.NotNil(t, sent.Stream)
				require.NotNil(t, sent.Store)
				assert.True(t, *sent.Stream)
				assert.False(t, *sent.Store)
			}
		})
	}
}

func TestSIWCChatCacheOptions(t *testing.T) {
	for _, remove := range []bool{false, true} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.Request.Header.Set("Content-Type", "application/json")
		info := &relaycommon.RelayInfo{
			RelayMode:       relayconstant.RelayModeChatCompletions,
			RequestURLPath:  "/v1/chat/completions",
			RelayFormat:     relaytypes.RelayFormatOpenAI,
			OriginModelName: "gpt-test",
			ChannelMeta: &relaycommon.ChannelMeta{
				ChannelType:       constant.ChannelTypeSIWC,
				UpstreamModelName: "gpt-test",
			},
		}
		if remove {
			info.ParamOverride = map[string]any{"operations": []any{
				map[string]any{"mode": "delete", "path": "prompt_cache_options"},
			}}
		}
		var chat dto.GeneralOpenAIRequest
		require.NoError(t, common.UnmarshalJsonStr(`{"model":"gpt-test","messages":[{"role":"user","content":"hello"}],"prompt_cache_key":"thread-A","prompt_cache_options":{"mode":"implicit","ttl":"30m"},"prompt_cache_retention":"24h"}`, &chat))
		a := &siwcrelay.Adaptor{}
		capture := &chatResponsesCapture{Adaptor: a, ResponsesRequestFinalizer: a}
		_, apiErr := textRequestViaResponses(c, info, capture, &chat)
		require.NotNil(t, apiErr) // intentional stop at capture
		var sent dto.OpenAIResponsesRequest
		require.NoError(t, common.Unmarshal(capture.body, &sent))
		require.JSONEq(t, `"thread-A"`, string(sent.PromptCacheKey))
		require.Empty(t, sent.PromptCacheRetention)
		if remove {
			require.Empty(t, sent.PromptCacheOptions)
		} else {
			require.JSONEq(t, `{"mode":"implicit","ttl":"30m"}`, string(sent.PromptCacheOptions))
		}
	}
}

func TestPrepareResponsesRequestRetainsConvertedAdaptor(t *testing.T) {
	type capturedRequest struct {
		path string
		body []byte
	}
	captured := make(chan capturedRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		captured <- capturedRequest{path: r.URL.Path, body: body}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl_1","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`))
	}))
	defer server.Close()

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Header.Set("Content-Type", "application/json")
	common.SetContextKey(c, constant.ContextKeyOriginalModel, "gpt-4o")
	common.SetContextKey(c, constant.ContextKeyChannelType, constant.ChannelTypeAdvancedCustom)
	common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, server.URL)
	common.SetContextKey(c, constant.ContextKeyChannelKey, "test-key")
	common.SetContextKey(c, constant.ContextKeyChannelOtherSetting, dto.ChannelOtherSettings{
		AdvancedCustom: &dto.AdvancedCustomConfig{Routes: []dto.AdvancedCustomRoute{{
			IncomingPath: "/v1/responses", UpstreamPath: "/v1/chat/completions", Converter: relayconvert.ConverterOpenAIResponsesToOpenAIChat,
		}}},
	})
	request := &dto.OpenAIResponsesRequest{Model: "gpt-4o", Input: []byte(`"hello"`)}
	info := relaycommon.GenRelayInfoResponses(c, request)
	adaptor, body, closer, apiErr := PrepareResponsesRequest(c, info, request)
	require.Nil(t, apiErr)
	defer closer.Close()
	response, err := adaptor.DoRequest(c, info, body)
	require.NoError(t, err)
	httpResponse, ok := response.(*http.Response)
	require.True(t, ok)
	usage, apiErr := adaptor.DoResponse(c, httpResponse, info)
	require.Nil(t, apiErr)
	require.IsType(t, &dto.Usage{}, usage)
	assert.Equal(t, 5, usage.(*dto.Usage).TotalTokens)

	upstream := <-captured
	assert.Equal(t, "/v1/chat/completions", upstream.path)
	var upstreamRequest dto.GeneralOpenAIRequest
	require.NoError(t, common.Unmarshal(upstream.body, &upstreamRequest))
	require.Len(t, upstreamRequest.Messages, 1)
	assert.Equal(t, "hello", upstreamRequest.Messages[0].StringContent())
	assert.Equal(t, []relaytypes.RelayFormat{relaytypes.RelayFormatOpenAIResponses, relaytypes.RelayFormatOpenAI}, info.RequestConversionChain)
}

func TestIsResponsesEventStreamContentType(t *testing.T) {
	tests := []struct {
		name        string
		contentType string
		want        bool
	}{
		{name: "plain", contentType: "text/event-stream", want: true},
		{name: "mixed case with charset", contentType: "Text/Event-Stream; charset=utf-8", want: true},
		{name: "json", contentType: "application/json", want: false},
		{name: "empty", contentType: "", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, isResponsesEventStreamContentType(tt.contentType))
		})
	}
}

func TestRecalcQuotaFromRatiosIgnoresInvalidMultipliers(t *testing.T) {
	info := &relaycommon.RelayInfo{
		PriceData: hosttypes.PriceData{
			Quota: 100,
		},
	}
	info.PriceData.AddOtherRatio("duration", 2)

	quota, ok := recalcQuotaFromRatios(info, map[string]float64{
		"duration": 3,
		"zero":     0,
		"negative": -1,
		"nan":      math.NaN(),
		"inf":      math.Inf(1),
	})

	require.True(t, ok)
	assert.Equal(t, 150, quota)
	assert.True(t, info.PriceData.HasOtherRatio("duration"))
}

func TestRecalcQuotaFromRatiosRejectsAllInvalidAdjustedRatios(t *testing.T) {
	info := &relaycommon.RelayInfo{
		PriceData: hosttypes.PriceData{
			Quota: 100,
		},
	}
	info.PriceData.AddOtherRatio("duration", 2)

	quota, ok := recalcQuotaFromRatios(info, map[string]float64{
		"zero":     0,
		"negative": -1,
		"nan":      math.NaN(),
		"inf":      math.Inf(1),
	})

	require.False(t, ok)
	assert.Equal(t, 0, quota)
	assert.True(t, info.PriceData.HasOtherRatio("duration"))
}

func TestTextRequestViaResponsesConvertsClaudeDirectly(t *testing.T) {
	type capturedRequest struct {
		path string
		body []byte
	}
	captured := make(chan capturedRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		captured <- capturedRequest{path: r.URL.Path, body: body}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id":"resp_1",
			"object":"response",
			"status":"completed",
			"model":"gpt-5.6-sol",
			"output":[{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],
			"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}
		}`))
	}))
	defer server.Close()

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	c.Request.Header.Set("Content-Type", "application/json")

	info := &relaycommon.RelayInfo{
		RelayMode:              relayconstant.RelayModeChatCompletions,
		RelayFormat:            relaytypes.RelayFormatClaude,
		OriginModelName:        "gpt-5.6-sol",
		RequestConversionChain: []relaytypes.RelayFormat{relaytypes.RelayFormatClaude},
		ChannelMeta: &relaycommon.ChannelMeta{
			ChannelType:       constant.ChannelTypeOpenAI,
			ChannelBaseUrl:    server.URL,
			ApiKey:            "test-key",
			UpstreamModelName: "gpt-5.6-sol",
		},
	}
	adaptor := &openaichannel.Adaptor{}
	adaptor.Init(info)
	request := &dto.ClaudeRequest{
		Model:    "gpt-5.6-sol",
		Thinking: &dto.Thinking{Type: "adaptive", Display: "summarized"},
		Messages: []dto.ClaudeMessage{{Role: "user", Content: "hello"}},
	}

	usage, apiErr := textRequestViaResponses(c, info, adaptor, request)

	require.Nil(t, apiErr)
	require.NotNil(t, usage)
	assert.Equal(t, 5, usage.TotalTokens)
	assert.Equal(t, []relaytypes.RelayFormat{relaytypes.RelayFormatClaude, relaytypes.RelayFormatOpenAIResponses}, info.RequestConversionChain)

	upstream := <-captured
	assert.Equal(t, "/v1/responses", upstream.path)
	var upstreamBody map[string]any
	require.NoError(t, common.Unmarshal(upstream.body, &upstreamBody))
	assert.NotContains(t, upstreamBody, "messages")
	reasoning, ok := upstreamBody["reasoning"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "high", reasoning["effort"])
	assert.Equal(t, "detailed", reasoning["summary"])

	var response dto.ClaudeResponse
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	require.Len(t, response.Content, 1)
	assert.Equal(t, "ok", response.Content[0].GetText())
}

func TestTextRequestViaResponsesPreservesFlatCustomTool(t *testing.T) {
	const flatTool = `{"type":"custom","name":"ApplyPatch","description":"Apply a patch","format":{"type":"grammar","syntax":"lark","definition":"start: \"x\""}}`
	const flatChoice = `{"type":"custom","name":"ApplyPatch"}`

	type capturedRequest struct {
		path string
		body []byte
	}
	captured := make(chan capturedRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		captured <- capturedRequest{path: r.URL.Path, body: body}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id":"resp_1",
			"object":"response",
			"status":"completed",
			"model":"gpt-test",
			"output":[{"type":"custom_tool_call","id":"ct_1","call_id":"call_1","name":"ApplyPatch","input":"*** Begin Patch\n*** End Patch"}],
			"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}
		}`))
	}))
	defer server.Close()

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	c.Request.Header.Set("Content-Type", "application/json")

	rawBody := []byte(`{"model":"gpt-test","messages":[{"role":"user","content":"edit"}],"tools":[` + flatTool + `],"tool_choice":` + flatChoice + `}`)
	var ingressReq dto.GeneralOpenAIRequest
	require.NoError(t, common.UnmarshalNoCopy(rawBody, &ingressReq))
	// TextHelper deep-copies the ingress request before every attempt.
	request, err := common.DeepCopy(&ingressReq)
	require.NoError(t, err)

	info := &relaycommon.RelayInfo{
		RelayMode:              relayconstant.RelayModeChatCompletions,
		RelayFormat:            relaytypes.RelayFormatOpenAI,
		OriginModelName:        "gpt-test",
		RequestConversionChain: []relaytypes.RelayFormat{relaytypes.RelayFormatOpenAI},
		ChannelMeta: &relaycommon.ChannelMeta{
			ChannelType:       constant.ChannelTypeOpenAI,
			ChannelBaseUrl:    server.URL,
			ApiKey:            "test-key",
			UpstreamModelName: "gpt-test",
		},
	}
	adaptor := &openaichannel.Adaptor{}
	adaptor.Init(info)

	usage, apiErr := textRequestViaResponses(c, info, adaptor, request)

	require.Nil(t, apiErr)
	require.NotNil(t, usage)
	assert.Equal(t, 5, usage.TotalTokens)

	upstream := <-captured
	assert.Equal(t, "/v1/responses", upstream.path)
	var upstreamReq dto.OpenAIResponsesRequest
	require.NoError(t, common.Unmarshal(upstream.body, &upstreamReq))
	assert.JSONEq(t, "["+flatTool+"]", string(upstreamReq.Tools))
	assert.JSONEq(t, flatChoice, string(upstreamReq.ToolChoice))

	var response dto.OpenAITextResponse
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	require.Len(t, response.Choices, 1)
	toolCalls := response.Choices[0].Message.ParseToolCalls()
	require.Len(t, toolCalls, 1)
	assert.Equal(t, dto.CustomType, toolCalls[0].Type)
	assert.JSONEq(t, `{"name":"ApplyPatch","input":"*** Begin Patch\n*** End Patch"}`, string(toolCalls[0].Custom))
}

func TestApplySystemPromptIfNeededSkipsToolLoadingMessages(t *testing.T) {
	tools := json.RawMessage(`[{"type":"function","function":{"name":"get_current_time","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]`)
	toolLoading := dto.Message{Role: "system", Tools: tools}
	user := dto.Message{Role: "user", Content: "What time is it in Beijing?"}

	tests := []struct {
		name         string
		messages     []dto.Message
		wantMessages []dto.Message
		wantOverride bool
	}{
		{
			name:     "tool loading message alone is not a system prompt",
			messages: []dto.Message{toolLoading, user},
			wantMessages: []dto.Message{
				{Role: "system", Content: "Answer in English."},
				toolLoading,
				user,
			},
		},
		{
			name:     "override targets the real system prompt only",
			messages: []dto.Message{toolLoading, {Role: "system", Content: "You are Kimi."}, user},
			wantMessages: []dto.Message{
				toolLoading,
				{Role: "system", Content: "Answer in English.\nYou are Kimi."},
				user,
			},
			wantOverride: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			info := &relaycommon.RelayInfo{
				ChannelMeta: &relaycommon.ChannelMeta{
					ChannelSetting: dto.ChannelSettings{
						SystemPrompt:         "Answer in English.",
						SystemPromptOverride: true,
					},
				},
			}
			request := &dto.GeneralOpenAIRequest{
				Model:    "kimi-k3",
				Messages: append([]dto.Message(nil), tt.messages...),
			}

			applySystemPromptIfNeeded(c, info, request)

			require.Len(t, request.Messages, len(tt.wantMessages))
			for i, want := range tt.wantMessages {
				got := request.Messages[i]
				assert.Equal(t, want.Role, got.Role, "message %d role", i)
				assert.Equal(t, want.Content, got.Content, "message %d content", i)
				if len(want.Tools) > 0 {
					assert.JSONEq(t, string(want.Tools), string(got.Tools), "message %d tools", i)
				} else {
					assert.Empty(t, got.Tools, "message %d tools", i)
				}
			}
			_, overrideSet := common.GetContextKey(c, constant.ContextKeySystemPromptOverride)
			assert.Equal(t, tt.wantOverride, overrideSet)
		})
	}
}
