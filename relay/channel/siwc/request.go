// Package siwc implements the Sign in with ChatGPT plan-usage protocol.
package siwc

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strconv"

	"github.com/MoeForge/moego/ojson"
)

const (
	resource      = "https://api.openai.com/v1"
	Resource      = resource
	Issuer        = "https://auth.openai.com"
	AuthorizeURL  = Issuer + "/api/accounts/authorize"
	TokenURL      = Issuer + "/api/accounts/oauth/token"
	DynamicClient = "dynamic_agent_client"
)

// Authorization generates independent PKCE, state and nonce values for one login.
// The caller must persist and validate the state, nonce and verifier until callback.
type Authorization struct{ URL, State, Nonce, Verifier string }

func NewAuthorization(endpoint, redirectURI, hostID, agentName string) (*Authorization, error) {
	return NewAuthorizationForClient(endpoint, redirectURI, hostID, agentName, DynamicClient)
}

func NewAuthorizationForClient(endpoint, redirectURI, hostID, agentName, clientID string) (*Authorization, error) {
	if hostID == "" || agentName == "" {
		return nil, errors.New("SIWC host ID and agent name are required")
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, errors.New("invalid authorization endpoint")
	}
	values := make([]string, 3)
	for i := range values {
		b := make([]byte, 32)
		if _, err = rand.Read(b); err != nil {
			return nil, err
		}
		values[i] = base64.RawURLEncoding.EncodeToString(b)
	}
	challenge := sha256.Sum256([]byte(values[2]))
	q := u.Query()
	q.Set("client_id", clientID)
	q.Set("response_type", "code")
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", "openid profile email offline_access resource.invoke chatgpt.tokens.use.direct")
	q.Set("resource", resource)
	q.Set("ext_agent_host_id", hostID)
	if clientID == DynamicClient {
		q.Set("agent_name_hint", agentName)
	}
	q.Set("state", values[0])
	q.Set("nonce", values[1])
	q.Set("code_challenge_method", "S256")
	q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(challenge[:]))
	u.RawQuery = q.Encode()
	return &Authorization{URL: u.String(), State: values[0], Nonce: values[1], Verifier: values[2]}, nil
}

// NormalizeResponses prepares a stateless SIWC Responses request. The caller
// must aggregate the upstream event stream if the downstream requested JSON.
func NormalizeResponses(raw []byte) ([]byte, bool, error) {
	// Do not round-trip a long prompt through map[string]any: it reorders
	// nested tool schemas and converts large integer literals to float64.
	if !ojson.ValidBytes(raw) || !ojson.GetBytesNoCopy(raw, "@this").IsObject() {
		return nil, false, errors.New("request must be a JSON object")
	}
	doc := ojson.NewDoc(raw)
	// Refuse ambiguous fields rather than editing only the first occurrence.
	seen := make(map[string]bool)
	duplicate := false
	doc.Get("@this").ForEach(func(key, _ ojson.Result) bool {
		duplicate = seen[key.Str]
		seen[key.Str] = true
		return !duplicate
	})
	if duplicate {
		return nil, false, errors.New("duplicate SIWC request field")
	}
	stream := doc.Get("stream").Type
	if stream != ojson.Null && stream != ojson.True && stream != ojson.False {
		return nil, false, errors.New("stream must be a boolean")
	}
	for _, key := range []string{"previous_response_id", "conversation", "background"} {
		v := doc.Get(key)
		if v.Type != ojson.Null && v.Type != ojson.False && !(v.Type == ojson.String && v.Str == "") {
			return nil, false, fmt.Errorf("SIWC does not support %s", key)
		}
	}
	input := doc.Get("input")
	if input.Type == ojson.String {
		if err := doc.Set("input", []map[string]string{{"role": "user", "content": input.Str}}); err != nil {
			return nil, false, err
		}
	} else if input.IsArray() {
		// Doc edits can invalidate the iterator. Collect positions first.
		var system []int
		i := 0
		input.ForEach(func(_, item ojson.Result) bool {
			kind := item.Get("type").Str
			if (kind == "" || kind == "message") && item.Get("role").Str == "system" {
				system = append(system, i)
			}
			i++
			return true
		})
		for _, index := range system {
			if err := doc.Set("input."+strconv.Itoa(index)+".role", "developer"); err != nil {
				return nil, false, err
			}
		}
	}
	// SIWC rejects the legacy retention parameter. Keep prompt_cache_key,
	// prompt_cache_options and message-level breakpoints exactly as supplied.
	for _, key := range []string{"temperature", "top_p", "metadata", "user", "safety_identifier", "truncation", "prompt_cache_retention", "max_tool_calls", "max_output_tokens", "moderation", "multi_agent", "prompt", "top_logprobs", "conversation", "background", "previous_response_id"} {
		if seen[key] {
			if err := doc.Delete(key); err != nil {
				return nil, false, err
			}
		}
	}
	if err := doc.Set("store", false); err != nil {
		return nil, false, err
	}
	if err := doc.Set("stream", true); err != nil {
		return nil, false, err
	}
	return doc.Bytes(), stream == ojson.True, nil
}
