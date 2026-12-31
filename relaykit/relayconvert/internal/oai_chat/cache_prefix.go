package oaichat

import (
	"encoding/json"

	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert/kitutil"
)

// Chat compatibility generates a completion. Do not turn it into a prewarm
// request, forward a comparison response ID, or synthesize a lifetime. An
// explicit-only request without a translatable boundary disables caching.
func chatCacheOptions(raw json.RawMessage, hasBreakpoint bool) json.RawMessage {
	var options struct {
		Mode string `json:"mode,omitempty"`
		TTL  string `json:"ttl,omitempty"`
	}
	if len(raw) == 0 || kitutil.Unmarshal(raw, &options) != nil {
		return nil
	}
	if options.Mode != "" && options.Mode != "implicit" && !(options.Mode == "explicit" && hasBreakpoint) {
		return nil
	}
	if options.TTL != "" && options.TTL != "30m" && options.TTL != "12h" {
		return nil
	}
	if options.Mode == "" && options.TTL == "" {
		return nil
	}
	encoded, _ := kitutil.Marshal(options)
	return encoded
}

// Read only the supported attributes of the original Chat block. Do not
// change the shared MediaContent parser used by other provider adaptors.
func chatCacheBreakpoint(block any) map[string]string {
	part, _ := block.(map[string]any)
	marker, ok := part["prompt_cache_breakpoint"].(map[string]any)
	if !ok {
		return nil
	}
	if mode, found := marker["mode"]; found && mode != "explicit" {
		return nil
	}
	out := map[string]string{"mode": "explicit"}
	if ttl, found := marker["ttl"]; found {
		if ttl != "30m" && ttl != "12h" {
			return nil
		}
		out["ttl"] = ttl.(string)
	}
	return out
}

// A Chat tool result is normally serialized as a string by the legacy
// converter. A marked text array must remain blocks, not JSON in model text.
func markedToolOutput(msg dto.Message, enabled bool) []map[string]any {
	parts, ok := msg.Content.([]any)
	if !enabled || !ok {
		return nil
	}
	marked := false
	blocks := make([]map[string]any, 0, len(parts))
	for _, raw := range parts {
		part, _ := raw.(map[string]any)
		text, ok := part["text"].(string)
		if !ok || part["type"] != dto.ContentTypeText {
			return nil
		}
		block := map[string]any{"type": "input_text", "text": text}
		if marker := chatCacheBreakpoint(raw); marker != nil {
			block["prompt_cache_breakpoint"] = marker
			marked = true
		}
		blocks = append(blocks, block)
	}
	if !marked {
		return nil
	}
	return blocks
}
