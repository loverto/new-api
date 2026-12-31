package service

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/samber/hot"
)

const chatCacheWindow = 15 * time.Minute

// Only these counters leave the process. Never expose a per-request drilldown
// or reuse channel affinity keys for diagnostics.
type ChatCacheCounters struct {
	Requests           int64 `json:"requests"`
	Measured           int64 `json:"measured"`
	InputTokens        int64 `json:"input_tokens"`
	CachedTokens       int64 `json:"cached_tokens"`
	CacheWriteTokens   int64 `json:"cache_write_tokens"`
	Keyed              int64 `json:"keyed"`
	Breakpoints        int64 `json:"breakpoints"`
	Compared           int64 `json:"compared"`
	Unpaired           int64 `json:"unpaired"`
	PrefixChanged      int64 `json:"prefix_changed"`
	InstructionChanged int64 `json:"instruction_changed"`
	HistoryChanged     int64 `json:"history_changed"`
	ToolsChanged       int64 `json:"tools_changed"`
	SettingsChanged    int64 `json:"settings_changed"`
	ModelChanged       int64 `json:"model_changed"`
	Extended           int64 `json:"extended"`
	Unchanged          int64 `json:"unchanged"`

	Derived             int64 `json:"derived"`
	DerivedMeasured     int64 `json:"derived_measured"`
	DerivedInputTokens  int64 `json:"derived_input_tokens"`
	DerivedCachedTokens int64 `json:"derived_cached_tokens"`
}

func (c *ChatCacheCounters) add(v ChatCacheCounters) {
	c.Requests += v.Requests
	c.Measured += v.Measured
	c.InputTokens += v.InputTokens
	c.CachedTokens += v.CachedTokens
	c.CacheWriteTokens += v.CacheWriteTokens
	c.Keyed += v.Keyed
	c.Derived += v.Derived
	c.DerivedMeasured += v.DerivedMeasured
	c.DerivedInputTokens += v.DerivedInputTokens
	c.DerivedCachedTokens += v.DerivedCachedTokens
	c.Breakpoints += v.Breakpoints
	c.Compared += v.Compared
	c.Unpaired += v.Unpaired
	c.PrefixChanged += v.PrefixChanged
	c.InstructionChanged += v.InstructionChanged
	c.HistoryChanged += v.HistoryChanged
	c.ToolsChanged += v.ToolsChanged
	c.SettingsChanged += v.SettingsChanged
	c.ModelChanged += v.ModelChanged
	c.Extended += v.Extended
	c.Unchanged += v.Unchanged
}

type ChatCacheStats struct {
	WindowMinutes int               `json:"window_minutes"`
	Observe       ChatCacheCounters `json:"observe"`
	Preserve      ChatCacheCounters `json:"preserve"`
}

type chatCacheDigest [16]byte

type chatCacheItem struct {
	digest      chatCacheDigest
	instruction bool
}

type ChatCacheSample struct {
	at                                 time.Time
	scope                              string
	preserve, keyed, breakpoint        bool
	derived                            bool
	instructions, tools, model, config chatCacheDigest
	items                              []chatCacheItem
}

var (
	chatCacheSecret = sync.OnceValue(func() []byte {
		key := make([]byte, 32)
		rand.Read(key)
		return key
	})
	chatCachePrevious = hot.NewHotCache[string, *ChatCacheSample](hot.LRU, 1024).WithTTL(chatCacheWindow).Build()
	chatCacheMu       sync.Mutex
	chatCacheBuckets  [chatCacheWindow / time.Second]struct {
		second int64
		stats  ChatCacheStats
	}
)

// CaptureChatCacheSample sees only the final egress JSON. Never retain a
// slice, string or ojson.Result pointing into that buffer. Bound both hashing
// work and retained item count; oversized inputs can still report usage.
func CaptureChatCacheSample(mode, derivedKey string, info *relaycommon.RelayInfo, body []byte) *ChatCacheSample {
	if mode != ChatCacheObserve && mode != ChatCachePreserve {
		return nil
	}
	s := &ChatCacheSample{at: time.Now(), preserve: mode == ChatCachePreserve}
	if len(body) > 4<<20 {
		// Skip structural hashing, not key attribution: large conversations
		// must still contribute their measured input to the right cohort.
		key := ojson.GetBytesNoCopy(body, "prompt_cache_key").Str
		s.keyed = key != ""
		s.derived = s.preserve && s.keyed && key == derivedKey
		return s
	}
	mac := hmac.New(sha256.New, chatCacheSecret())
	digest := func(value string) chatCacheDigest {
		mac.Reset()
		mac.Write(common.StringToByteSlice(value))
		return chatCacheDigest(mac.Sum(nil)[:16])
	}
	var input ojson.Result
	var cacheKey string
	settings := hmac.New(sha256.New, chatCacheSecret())
	ojson.GetBytesNoCopy(body, "@this").ForEach(func(key, v ojson.Result) bool {
		switch key.Str {
		case "prompt_cache_key":
			cacheKey = v.Str
			s.keyed = cacheKey != ""
			// Attribute only a key that survived conversion and actually
			// reached egress. Never infer provenance from a client key's shape.
			s.derived = s.preserve && s.keyed && cacheKey == derivedKey
		case "model":
			s.model = digest(v.Raw)
		case "instructions":
			s.instructions = digest(v.Raw)
		case "input":
			input = v
		case "tools":
			s.tools = digest(v.Raw)
		case "reasoning", "text", "tool_choice", "parallel_tool_calls", "service_tier", "prompt_cache_options":
			settings.Write(common.StringToByteSlice(key.Str))
			settings.Write([]byte{0})
			settings.Write(common.StringToByteSlice(v.Raw))
			settings.Write([]byte{0})
		}
		return true
	})
	mac.Reset()
	fmt.Fprintf(mac, "%s:%d:%d:%d:", mode, info.ChannelId, info.UserId, info.TokenId)
	mac.Write(common.StringToByteSlice(cacheKey))
	s.scope = string(mac.Sum(nil))
	s.config = chatCacheDigest(settings.Sum(nil)[:16])
	if info.TokenId <= 0 || info.UserId <= 0 || !input.IsArray() {
		s.scope = ""
		return s
	}
	input.ForEach(func(_, item ojson.Result) bool {
		if len(s.items) >= 512 {
			s.scope, s.items = "", nil
			return false
		}
		role := item.Get("role").Str
		s.items = append(s.items, chatCacheItem{digest(item.Raw), role == "system" || role == "developer"})
		if !s.breakpoint {
			for _, field := range []string{"content", "output"} {
				parts := item.Get(field)
				if parts.IsArray() {
					parts.ForEach(func(_, part ojson.Result) bool {
						s.breakpoint = part.Get("prompt_cache_breakpoint").IsObject()
						return !s.breakpoint
					})
				}
				if s.breakpoint {
					break
				}
			}
		}
		return true
	})
	return s
}

// An adjacent sample is a candidate, not proof of conversation identity or
// of an upstream cache hit. Never classify overlapping requests as a pair.
func (s *ChatCacheSample) compare(previous *ChatCacheSample) ChatCacheCounters {
	c := ChatCacheCounters{Requests: 1}
	if s.keyed {
		c.Keyed++
	}
	if s.derived {
		c.Derived++
	}
	if s.breakpoint {
		c.Breakpoints++
	}
	if previous == nil || previous.at.After(s.at) || s.at.Sub(previous.at) >= chatCacheWindow {
		c.Unpaired++
		return c
	}
	c.Compared++
	if s.tools != previous.tools {
		c.ToolsChanged++
	}
	if s.model != previous.model {
		c.ModelChanged++
	}
	if s.config != previous.config || s.model != previous.model {
		c.SettingsChanged++
	}
	i := 0
	for i < len(s.items) && i < len(previous.items) && s.items[i] == previous.items[i] {
		i++
	}
	switch {
	case s.instructions != previous.instructions:
		c.InstructionChanged++
	case i < len(previous.items):
		if previous.items[i].instruction || (i < len(s.items) && s.items[i].instruction) {
			c.InstructionChanged++
		} else {
			c.HistoryChanged++
		}
	case c.ToolsChanged == 0 && c.SettingsChanged == 0:
		if len(s.items) > i {
			c.Extended++
		} else {
			c.Unchanged++
		}
	}
	c.PrefixChanged = c.InstructionChanged + c.HistoryChanged
	return c
}

// Finish reads (never modifies) the provider's snapshot. Missing details,
// estimates and abnormal streams must not count as observed zero-cache reads.
func (s *ChatCacheSample) Finish(usage *dto.Usage, status *relaycommon.StreamStatus, estimated bool) {
	if s == nil || usage == nil {
		return
	}
	outcome := status.OutcomeSnapshot()
	if outcome.HasErrors || (outcome.EndReason != "" && !status.IsNormalEnd()) ||
		(outcome.Response != "" && outcome.Response != relaycommon.ResponseOutcomeCompleted) ||
		(outcome.ExpectsTerminal && outcome.Response == "") {
		return
	}
	chatCacheMu.Lock()
	defer chatCacheMu.Unlock()
	now := time.Now()
	var previous *ChatCacheSample
	if s.scope != "" && now.Sub(s.at) < chatCacheWindow {
		previous, _, _ = chatCachePrevious.Get(s.scope)
		// Store the completion time, not the start time, for overlap checks.
		completed := *s
		completed.at = now
		chatCachePrevious.SetWithTTL(s.scope, &completed, chatCacheWindow)
	}
	c := s.compare(previous)
	billing := usage.BillingUsage
	if !estimated && billing != nil && !billing.Estimated && billing.OpenAIUsage != nil {
		raw := billing.OpenAIUsage
		d := raw.InputTokensDetails
		if d != nil && raw.InputTokens > 0 && raw.InputTokens <= math.MaxInt32 &&
			d.CachedTokens >= 0 && d.CachedTokens <= raw.InputTokens &&
			d.CacheWriteTokens >= 0 && d.CacheWriteTokens <= math.MaxInt32 {
			c.Measured = 1
			c.InputTokens = int64(raw.InputTokens)
			c.CachedTokens = int64(d.CachedTokens)
			c.CacheWriteTokens = int64(d.CacheWriteTokens)
			if s.derived {
				c.DerivedMeasured = 1
				c.DerivedInputTokens = c.InputTokens
				c.DerivedCachedTokens = c.CachedTokens
			}
		}
	}
	second := now.Unix()
	b := &chatCacheBuckets[second%int64(len(chatCacheBuckets))]
	if b.second != second {
		b.second, b.stats = second, ChatCacheStats{}
	}
	if s.preserve {
		b.stats.Preserve.add(c)
	} else {
		b.stats.Observe.add(c)
	}
}

func GetChatCacheStats() ChatCacheStats {
	chatCacheMu.Lock()
	defer chatCacheMu.Unlock()
	now := time.Now().Unix()
	stats := ChatCacheStats{WindowMinutes: int(chatCacheWindow / time.Minute)}
	for i := range chatCacheBuckets {
		b := &chatCacheBuckets[i]
		if age := now - b.second; age >= 0 && age < int64(len(chatCacheBuckets)) {
			stats.Observe.add(b.stats.Observe)
			stats.Preserve.add(b.stats.Preserve)
		}
	}
	return stats
}
