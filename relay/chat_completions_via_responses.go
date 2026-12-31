package relay

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relay/channel"
	"github.com/QuantumNous/new-api/relay/channel/newapi"
	openaichannel "github.com/QuantumNous/new-api/relay/channel/openai"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/requestplugin"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/tokenkit"

	"github.com/gin-gonic/gin"
)

func applySystemPromptIfNeeded(c *gin.Context, info *relaycommon.RelayInfo, request *dto.GeneralOpenAIRequest) {
	if info == nil || request == nil {
		return
	}
	if info.ChannelSetting.SystemPrompt == "" {
		return
	}

	systemRole := request.GetSystemRoleName()

	// A Kimi K3 dynamic tool loading message ({"role":"system","tools":[...]})
	// declares tools rather than a system prompt and must never receive content.
	containSystemPrompt := false
	for _, message := range request.Messages {
		if message.Role == systemRole && len(message.Tools) == 0 {
			containSystemPrompt = true
			break
		}
	}
	if !containSystemPrompt {
		systemMessage := dto.Message{
			Role:    systemRole,
			Content: info.ChannelSetting.SystemPrompt,
		}
		request.Messages = append([]dto.Message{systemMessage}, request.Messages...)
		return
	}

	if !info.ChannelSetting.SystemPromptOverride {
		return
	}

	common.SetContextKey(c, constant.ContextKeySystemPromptOverride, true)
	for i, message := range request.Messages {
		if message.Role != systemRole || len(message.Tools) > 0 {
			continue
		}
		if message.IsStringContent() {
			request.Messages[i].SetStringContent(info.ChannelSetting.SystemPrompt + "\n" + message.StringContent())
			return
		}
		contents := message.ParseContent()
		contents = append([]dto.MediaContent{
			{
				Type: dto.ContentTypeText,
				Text: info.ChannelSetting.SystemPrompt,
			},
		}, contents...)
		request.Messages[i].Content = contents
		return
	}
}

func textRequestViaResponses(c *gin.Context, info *relaycommon.RelayInfo, adaptor channel.Adaptor, request any) (*dto.Usage, *types.NewAPIError) {
	// A chat request takes the outbound plugins and the param override in
	// chat form, before the conversion.
	outboundApplied := false
	var cache service.ChatCachePolicy
	var derivedKey string
	if chatRequest, ok := request.(*dto.GeneralOpenAIRequest); ok {
		chatJSON, err := common.Marshal(chatRequest)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
		}

		chatJSON, err = relaycommon.RemoveDisabledFields(chatJSON, info.ChannelOtherSettings, info.ChannelSetting.PassThroughBodyEnabled)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
		}

		cache = service.SelectChatCachePolicy(c, info, chatRequest.Model)
		canMark := cache.Mode == service.ChatCachePreserve && cache.DeveloperBreakpoint &&
			len(info.ParamOverride) == 0 && len(chatRequest.PromptCacheOptions) == 0 &&
			len(chatRequest.PromptCacheRetention) == 0 && !bytes.Contains(chatJSON, []byte(`"prompt_cache_breakpoint"`))
		chatJSON, apiErr := requestplugin.Outbound(c, info, chatJSON)
		if apiErr != nil {
			return nil, apiErr
		}
		if len(info.ParamOverride) > 0 {
			chatJSON, err = relaycommon.ApplyParamOverrideWithRelayInfo(chatJSON, info)
			if err != nil {
				return nil, newAPIErrorFromParamOverride(err)
			}
		}
		outboundApplied = true

		var overriddenChatReq dto.GeneralOpenAIRequest
		if err := common.Unmarshal(chatJSON, &overriddenChatReq); err != nil {
			return nil, types.NewError(err, types.ErrorCodeChannelParamOverrideInvalid, types.ErrOptionWithSkipRetry())
		}
		if cache.Mode != "" && overriddenChatReq.Model != chatRequest.Model {
			cache = service.ChatCachePolicy{}
		}
		// Only the attempt-local copy may acquire a key. Never undo an explicit
		// client key, plugin removal or channel override on a retry.
		if cache.Mode == service.ChatCachePreserve && cache.DeriveConversationKey &&
			chatRequest.PromptCacheKey == "" && overriddenChatReq.PromptCacheKey == "" && len(info.ParamOverride) == 0 {
			derivedKey = workBuddyConversationKey(c, info, overriddenChatReq.Model)
			overriddenChatReq.PromptCacheKey = derivedKey
		}
		if canMark && cache.Mode == service.ChatCachePreserve && !bytes.Contains(chatJSON, []byte(`"prompt_cache_breakpoint"`)) {
			markInitialDeveloperText(&overriddenChatReq)
		}
		request = &overriddenChatReq
	}

	if cache.Mode == service.ChatCachePreserve {
		info.ConvOptions().PreserveChatCachePrefix = true
	}
	result, err := service.ConvertRequest(c, info, types.RelayFormatOpenAIResponses, request)
	if cache.Mode == service.ChatCachePreserve {
		info.ConvOptions().PreserveChatCachePrefix = false
	}
	if err != nil {
		return nil, types.NewErrorWithStatusCode(err, types.ErrorCodeInvalidRequest, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
	}
	responsesReq, ok := result.Value.(*dto.OpenAIResponsesRequest)
	if !ok {
		return nil, types.NewError(fmt.Errorf("expected OpenAI responses request, got %T", result.Value), types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
	}
	// Direct SIWC retains its existing post-policy pass-through independent
	// of the opt-in Chat cache profile on New API channels.
	if chat, ok := request.(*dto.GeneralOpenAIRequest); ok && info.ChannelType == constant.ChannelTypeSIWC {
		responsesReq.PromptCacheOptions = chat.PromptCacheOptions
	}
	return relayResponsesRequest(c, info, adaptor, responsesReq, outboundApplied, cache.Mode, derivedKey)
}

// X-Conversation-Id is an untrusted routing hint, never an identity or a
// credential. Scope it to the authenticated tenant and selected model, not
// to message text, request IDs, tool definitions or an individual process.
func workBuddyConversationKey(c *gin.Context, info *relaycommon.RelayInfo, model string) string {
	const header = "X-Conversation-Id"
	if info.IsChannelTest || info.IsPlayground || info.UserId <= 0 || info.TokenId <= 0 ||
		info.OriginModelName == "" || model == "" || common.CryptoSecret == "" ||
		c.Request.Method != http.MethodPost || len(c.Request.Header.Values("User-Agent")) != 1 ||
		!strings.Contains(strings.ToLower(c.Request.UserAgent()), "workbuddy") {
		return ""
	}
	values := c.Request.Header.Values(header)
	if len(values) != 1 || len(values[0]) == 0 || len(values[0]) > 256 {
		return ""
	}
	id := values[0]
	for i := range len(id) {
		if id[i] < '!' || id[i] > '~' || id[i] == ',' {
			return ""
		}
	}
	switch strings.ToLower(id) {
	case "null", "undefined", "none":
		return ""
	}
	// Leave independent header policies in charge. In particular, don't
	// pair a derived key with a raw ID forwarded by a pass-through rule.
	for name, value := range relaycommon.GetEffectiveHeaderOverride(info) {
		template, _ := value.(string)
		if strings.EqualFold(name, header) || channel.IsHeaderPassthroughRuleKey(name) ||
			(strings.HasPrefix(template, "{client_header:") && strings.Contains(strings.ToLower(template), "x-conversation-id")) {
			return ""
		}
	}
	for _, effect := range info.RequestPluginHeaders {
		for _, name := range effect.Remove {
			if strings.EqualFold(strings.TrimSpace(name), header) {
				return ""
			}
		}
		for name := range effect.Set {
			if strings.EqualFold(strings.TrimSpace(name), header) {
				return ""
			}
		}
	}
	for _, record := range info.RequestPluginRecord {
		if record.MoreChanges != 0 || record.Truncated != 0 {
			return ""
		}
		for _, change := range record.Changes {
			if change.Path == "prompt_cache_key" || change.From == "prompt_cache_key" {
				return ""
			}
		}
	}
	scope := fmt.Sprintf("%d:%d:%d:%q:%q:%q:%q", info.ChannelId, info.UserId, info.TokenId,
		info.UsingGroup, info.OriginModelName, model, id)
	return common.GenerateHMAC("workbuddy-prompt-cache-v1:" + scope)
}

// Session-Id is a Responses routing hint, not a credential. Never replace
// existing session metadata or undo a plugin's decision to remove it. Check
// both spellings because intermediaries can normalize '_' and '-' differently.
func workBuddySessionHeaderAvailable(c *gin.Context, info *relaycommon.RelayInfo) bool {
	reserved := func(name string) bool {
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "session-id", "session_id", "thread-id", "thread_id",
			"x-codex-turn-state", "x-codex-window-id", "x-codex-parent-thread-id":
			return true
		}
		return false
	}
	for name := range c.Request.Header {
		if reserved(name) {
			return false
		}
	}
	for name := range info.HeadersOverride {
		if reserved(name) {
			return false
		}
	}
	if info.UseRuntimeHeadersOverride {
		return false
	}
	for _, effect := range info.RequestPluginHeaders {
		for _, name := range effect.Remove {
			if reserved(name) {
				return false
			}
		}
		for name := range effect.Set {
			if reserved(name) {
				return false
			}
		}
	}
	return true
}

// Explicit markers can cause additional cache writes. This separate opt-in
// only marks the first long instruction block, never changes the cache mode
// or TTL, and leaves caller-selected controls and short/dynamic tails alone.
func markInitialDeveloperText(chat *dto.GeneralOpenAIRequest) {
	if len(chat.Messages) == 0 || len(chat.PromptCacheOptions) != 0 || len(chat.PromptCacheRetention) != 0 ||
		!(strings.HasPrefix(chat.Model, "gpt-6") || strings.HasPrefix(chat.Model, "gpt-5.6")) {
		return
	}
	msg := &chat.Messages[0]
	if msg.Role != "developer" && msg.Role != "system" {
		return
	}
	text, plain := msg.Content.(string)
	var block map[string]any
	if !plain {
		parts, _ := msg.Content.([]any)
		if len(parts) == 0 {
			return
		}
		block, _ = parts[0].(map[string]any)
		if block["type"] != dto.ContentTypeText || block["prompt_cache_breakpoint"] != nil {
			return
		}
		text, _ = block["text"].(string)
	}
	if len(text) < 1024 || len(text) > 64<<10 || tokenkit.Count(chat.Model, text) < 1024 {
		return
	}
	if plain {
		block = map[string]any{"type": "text", "text": text}
		msg.Content = []any{block}
	}
	block["prompt_cache_breakpoint"] = map[string]any{"mode": "explicit"}
}

func relayResponsesRequest(c *gin.Context, info *relaycommon.RelayInfo, adaptor channel.Adaptor, responsesReq *dto.OpenAIResponsesRequest, outboundApplied bool, cacheMode, derivedKey string) (result *dto.Usage, resultErr *types.NewAPIError) {
	savedRelayMode := info.RelayMode
	savedRequestURLPath := info.RequestURLPath
	defer func() {
		info.RelayMode = savedRelayMode
		info.RequestURLPath = savedRequestURLPath
	}()

	info.RelayMode = relayconstant.RelayModeResponses
	info.RequestURLPath = "/v1/responses"

	convertedRequest, err := adaptor.ConvertOpenAIResponsesRequest(c, info, *responsesReq)
	if err != nil {
		return nil, newConvertRequestFailedError(c, info, err)
	}
	relaycommon.AppendRequestConversionFromRequest(info, convertedRequest)

	jsonData, err := common.Marshal(convertedRequest)
	if err != nil {
		return nil, types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
	}

	jsonData, err = relaycommon.RemoveDisabledFields(jsonData, info.ChannelOtherSettings, info.ChannelSetting.PassThroughBodyEnabled)
	if err != nil {
		return nil, types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
	}
	if !outboundApplied {
		var apiErr *types.NewAPIError
		if jsonData, apiErr = requestplugin.Outbound(c, info, jsonData); apiErr != nil {
			return nil, apiErr
		}
		if len(info.ParamOverride) > 0 {
			jsonData, err = relaycommon.ApplyParamOverrideWithRelayInfo(jsonData, info)
			if err != nil {
				return nil, newAPIErrorFromParamOverride(err)
			}
		}
	}
	// Before SIWC this Chat conversion path did not finalize other channels.
	// Leave the separate native Responses path (including DeepSeek) unchanged.
	if finalizer, ok := adaptor.(channel.ResponsesRequestFinalizer); ok && info.ChannelType == constant.ChannelTypeSIWC {
		jsonData, err = finalizer.FinalizeResponsesRequest(info, jsonData)
		if err != nil {
			return nil, newConvertRequestFailedError(c, info, err)
		}
	}
	if apiErr := requestplugin.Egress(c, info, jsonData); apiErr != nil {
		return nil, apiErr
	}
	// ChatGPT uses the Responses session-id header for cache affinity. The
	// next New API hop uses the body key to select its pass_headers rule.
	// Only mirror our own scoped key if it survived conversion unchanged.
	// https://github.com/openai/codex/blob/640a5d9e2442628656617620ff45059c2c2aacc2/codex-rs/core/src/client.rs#L865-L874
	if derivedKey != "" && cacheMode == service.ChatCachePreserve && info.ChannelType == constant.ChannelTypeNewAPI {
		if a, ok := adaptor.(*newapi.Adaptor); ok && workBuddySessionHeaderAvailable(c, info) &&
			ojson.GetBytesNoCopy(jsonData, "prompt_cache_key").Str == derivedKey {
			adaptor = a.WithResponsesSessionID(derivedKey)
		}
	}
	if sample := service.CaptureChatCacheSample(cacheMode, derivedKey, info, jsonData); sample != nil {
		defer func() {
			if resultErr == nil && c.Request.Context().Err() == nil {
				sample.Finish(result, info.StreamStatus, common.GetContextKeyBool(c, constant.ContextKeyLocalCountTokens))
			}
		}()
	}

	body, closer, err := relaycommon.NewOutboundJSONBody(jsonData)
	if err != nil {
		return nil, types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
	}
	defer closer.Close()
	jsonData = nil
	var requestBody io.Reader = body

	var httpResp *http.Response
	resp, err := adaptor.DoRequest(c, info, requestBody)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeDoRequestFailed, http.StatusInternalServerError)
	}
	if resp == nil {
		return nil, types.NewOpenAIError(nil, types.ErrorCodeBadResponse, http.StatusInternalServerError)
	}

	statusCodeMappingStr := c.GetString("status_code_mapping")

	httpResp = resp.(*http.Response)
	clientStream := info.IsStream
	upstreamStream := isResponsesEventStreamContentType(httpResp.Header.Get("Content-Type"))
	info.IsStream = clientStream || upstreamStream
	if httpResp.StatusCode != http.StatusOK {
		newApiErr := service.RelayErrorHandler(c.Request.Context(), httpResp, false)
		service.ResetStatusCode(newApiErr, statusCodeMappingStr)
		return nil, newApiErr
	}

	if upstreamStream && clientStream {
		usage, newApiErr := openaichannel.OaiResponsesToChatStreamHandler(c, info, httpResp)
		if newApiErr != nil {
			service.ResetStatusCode(newApiErr, statusCodeMappingStr)
			return nil, newApiErr
		}
		return usage, nil
	}
	if upstreamStream {
		info.IsStream = false
		usage, newApiErr := openaichannel.OaiResponsesToChatBufferedStreamHandler(c, info, httpResp)
		if newApiErr != nil {
			service.ResetStatusCode(newApiErr, statusCodeMappingStr)
			return nil, newApiErr
		}
		return usage, nil
	}

	usage, newApiErr := openaichannel.OaiResponsesToChatHandler(c, info, httpResp)
	if newApiErr != nil {
		service.ResetStatusCode(newApiErr, statusCodeMappingStr)
		return nil, newApiErr
	}
	return usage, nil
}

func isResponsesEventStreamContentType(contentType string) bool {
	return strings.Contains(strings.ToLower(contentType), "text/event-stream")
}
