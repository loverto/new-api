package service

import (
	"slices"
	"strings"
	"sync"

	"github.com/MoeForge/moego/regexp"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/gin-gonic/gin"
)

// Chat→Responses upgrade policy is host routing logic (it decides *whether*
// to convert, reading host settings), so it lives here, not in relayconvert.

var chatResponsesRegexCache sync.Map // map[string]*regexp.Regexp

func matchAnyModelPattern(patterns []string, model string) bool {
	if len(patterns) == 0 || model == "" {
		return false
	}
	for _, pattern := range patterns {
		if pattern == "" {
			continue
		}
		re, ok := chatResponsesRegexCache.Load(pattern)
		if !ok {
			compiled, err := regexp.Compile(pattern)
			if err != nil {
				// Treat invalid patterns as non-matching to avoid breaking runtime traffic.
				continue
			}
			re = compiled
			chatResponsesRegexCache.Store(pattern, re)
		}
		if re.(*regexp.Regexp).MatchString(model) {
			return true
		}
	}
	return false
}

func ShouldChatCompletionsUseResponsesPolicy(policy model_setting.ChatCompletionsToResponsesPolicy, channelID int, channelType int, model string) bool {
	if !policy.IsChannelEnabled(channelID, channelType) {
		return false
	}
	return matchAnyModelPattern(policy.ModelPatterns, model)
}

func ShouldChatCompletionsUseResponsesGlobal(channelID int, channelType int, model string) bool {
	common.OptionMapRWMutex.RLock()
	defer common.OptionMapRWMutex.RUnlock()
	return ShouldChatCompletionsUseResponsesPolicy(
		model_setting.GetGlobalSettings().ChatCompletionsToResponsesPolicy,
		channelID,
		channelType,
		model,
	)
}

const (
	ChatCacheObserve  = "observe"
	ChatCachePreserve = "preserve"
)

type ChatCachePolicy struct {
	Mode                  string `json:"mode"`
	UserAgentContains     string `json:"user_agent_contains"`
	DeveloperBreakpoint   bool   `json:"developer_breakpoint"`
	DeriveConversationKey bool   `json:"derive_conversation_key"`
}

// SelectChatCachePolicy is an extra restriction on an already selected Chat
// conversion, never a routing rule. Read a fresh, complete option: the global
// settings decoder merges structs in place, so a removed opt-in or channel
// list must not survive a settings refresh. No option is written on startup.
func SelectChatCachePolicy(c *gin.Context, info *relaycommon.RelayInfo, outgoingModel string) ChatCachePolicy {
	if info == nil || info.ChannelMeta == nil || info.ChannelType != constant.ChannelTypeNewAPI ||
		info.ChannelId <= 0 || info.ChannelSetting.PassThroughBodyEnabled ||
		info.RelayFormat != types.RelayFormatOpenAI || info.RelayMode != relayconstant.RelayModeChatCompletions ||
		c.Request.URL.Path != "/v1/chat/completions" {
		return ChatCachePolicy{}
	}
	common.OptionMapRWMutex.RLock()
	raw := common.OptionMap["global.chat_completions_to_responses_policy"]
	passThrough := model_setting.GetGlobalSettings().PassThroughRequestEnabled
	common.OptionMapRWMutex.RUnlock()
	if passThrough || !strings.Contains(raw, `"workbuddy_cache"`) {
		return ChatCachePolicy{}
	}
	var p struct {
		model_setting.ChatCompletionsToResponsesPolicy
		Cache ChatCachePolicy `json:"workbuddy_cache"`
	}
	p.AllChannels = true // require an explicit false, not just a channel type
	if common.UnmarshalJsonStr(raw, &p) != nil || !p.Enabled || p.AllChannels ||
		!slices.Contains(p.ChannelIDs, info.ChannelId) ||
		(p.Cache.Mode != ChatCacheObserve && p.Cache.Mode != ChatCachePreserve) ||
		!matchAnyModelPattern(p.ModelPatterns, info.OriginModelName) ||
		!matchAnyModelPattern(p.ModelPatterns, outgoingModel) {
		return ChatCachePolicy{}
	}
	ua := strings.TrimSpace(p.Cache.UserAgentContains)
	if ua != "" && !strings.Contains(strings.ToLower(c.Request.UserAgent()), strings.ToLower(ua)) {
		return ChatCachePolicy{}
	}
	return p.Cache
}
