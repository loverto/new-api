package siwc

import (
	"crypto/sha256"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/QuantumNous/new-api/common"
	"github.com/samber/hot"
)

// The public SIWC endpoints do not promise a usage API. Recognize the same
// optional observations as Codex (codex-rs/codex-api/src/rate_limits.rs)
// without making an extra request or using a Codex credential.
type UsageWindow struct {
	RemainingPercent float64 `json:"remaining_percent"`
	ResetAt          int64   `json:"reset_at,omitempty"`
}

type Credits struct {
	HasCredits bool     `json:"has_credits"`
	Unlimited  bool     `json:"unlimited"`
	Balance    *float64 `json:"balance,omitempty"`
}

type PlanUsage struct {
	ObservedAt int64        `json:"observed_at,omitempty"`
	FiveHour   *UsageWindow `json:"five_hour,omitempty"`
	Weekly     *UsageWindow `json:"weekly,omitempty"`
	Credits    *Credits     `json:"credits,omitempty"`
	PlanType   string       `json:"plan_type,omitempty"`
}

// Keep observations out of channel configuration, logs and the billing ledger.
// Bind to the exact channel and authorization used by the upstream request,
// not the potentially stale relay cache. Rotation also retires the old sample.
const sampleTTL = 15 * time.Minute

var usageCache = hot.NewHotCache[string, PlanUsage](hot.LRU, 4096).WithTTL(sampleTTL).Build()

// UsageObserver combines headers and events from one upstream response only.
// It holds neither the access token nor the account profile.
type UsageObserver struct {
	key     string
	current PlanUsage
}

func NewUsageObserver(channelID int, accessToken string) *UsageObserver {
	if channelID <= 0 || accessToken == "" {
		return &UsageObserver{}
	}
	sum := sha256.Sum256([]byte(strconv.Itoa(channelID) + ":" + accessToken))
	return &UsageObserver{key: string(sum[:])}
}

func (a *UsageObserver) Snapshot(now int64) PlanUsage {
	if a.key == "" {
		return PlanUsage{}
	}
	u, found, err := usageCache.Get(a.key)
	if err != nil || !found || u.ObservedAt > now || now-u.ObservedAt >= int64(sampleTTL/time.Second) {
		return PlanUsage{}
	}
	if w := u.FiveHour; w != nil && w.ResetAt != 0 && w.ResetAt <= now {
		u.FiveHour = nil
	}
	if w := u.Weekly; w != nil && w.ResetAt != 0 && w.ResetAt <= now {
		u.Weekly = nil
	}
	if u.empty() {
		return PlanUsage{}
	}
	return u
}

func (u PlanUsage) empty() bool {
	return u.FiveHour == nil && u.Weekly == nil && u.Credits == nil && u.PlanType == ""
}

func (a *UsageObserver) remember(u PlanUsage, now int64) {
	if a.key == "" || u.empty() {
		return
	}
	// A partial event must not extend the lifetime of earlier fields.
	if a.current.ObservedAt == 0 || now-a.current.ObservedAt >= int64(sampleTTL/time.Second) {
		a.current = PlanUsage{ObservedAt: now}
	}
	if u.PlanType != "" {
		a.current.PlanType = u.PlanType
	}
	if u.FiveHour != nil {
		a.current.FiveHour = u.FiveHour
	}
	if u.Weekly != nil {
		a.current.Weekly = u.Weekly
	}
	if u.Credits != nil {
		a.current.Credits = u.Credits
	}
	usageCache.SetWithTTL(a.key, a.current, sampleTTL)
}

func (u *PlanUsage) window(minutes int64, used float64, reset, now int64) {
	if minutes != 5*60 && minutes != 7*24*60 {
		return
	}
	if math.IsNaN(used) || used < 0 || used > 100 ||
		(reset != 0 && (reset <= now || reset > now+minutes*60+300)) {
		return
	}
	w := &UsageWindow{RemainingPercent: 100 - used, ResetAt: reset}
	if minutes == 5*60 {
		u.FiveHour = w
	} else {
		u.Weekly = w
	}
}

func credits(has, unlimited bool, raw string) *Credits {
	c := &Credits{HasCredits: has, Unlimited: unlimited}
	if n, err := strconv.ParseFloat(strings.TrimSpace(raw), 64); err == nil && n >= 0 && !math.IsInf(n, 0) {
		c.Balance = &n
	}
	return c
}

func one(h http.Header, name string) string {
	if values := h.Values(name); len(values) == 1 {
		return strings.TrimSpace(values[0])
	}
	return ""
}

// ObserveHeaders consumes only upstream metadata, never client headers.
// Don't forward account-level credit data to downstream API key holders.
func (a *UsageObserver) ObserveHeaders(resp *http.Response) {
	h := resp.Header
	var u PlanUsage
	now := time.Now().Unix()
	for _, prefix := range []string{"X-Codex-Primary-", "X-Codex-Secondary-"} {
		if h.Get(prefix+"Window-Minutes") == "" {
			continue
		}
		duration, err := strconv.ParseInt(one(h, prefix+"Window-Minutes"), 10, 64)
		used, pctErr := strconv.ParseFloat(one(h, prefix+"Used-Percent"), 64)
		if err != nil || pctErr != nil {
			continue
		}
		var reset int64
		if len(h.Values(prefix+"Reset-At")) != 0 {
			reset, err = strconv.ParseInt(one(h, prefix+"Reset-At"), 10, 64)
			if err != nil || reset <= 0 {
				continue
			}
		}
		u.window(duration, used, reset, now)
	}
	if h.Get("X-Codex-Credits-Has-Credits") != "" {
		has, hasErr := strconv.ParseBool(one(h, "X-Codex-Credits-Has-Credits"))
		unlimited, limitErr := strconv.ParseBool(one(h, "X-Codex-Credits-Unlimited"))
		if hasErr == nil && limitErr == nil {
			u.Credits = credits(has, unlimited, one(h, "X-Codex-Credits-Balance"))
		}
	}
	for k := range h {
		switch name := strings.ToLower(k); {
		case strings.HasPrefix(name, "x-codex-primary-"), strings.HasPrefix(name, "x-codex-secondary-"),
			strings.HasPrefix(name, "x-codex-credits-"):
			delete(h, k)
		}
	}
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusTooManyRequests {
		a.remember(u, now)
	}
}

type eventWindow struct {
	Minutes int64    `json:"window_minutes"`
	Used    *float64 `json:"used_percent"`
	ResetAt int64    `json:"reset_at"`
}

// ConsumePrivateEvent returns true only for an account event. A limit reached error
// alone is not evidence that all credits or either window have been exhausted.
func (a *UsageObserver) ConsumePrivateEvent(data string) bool {
	if ojson.Get(data, "type").String() != "codex.rate_limits" {
		return false
	}
	var event struct {
		Plan    string `json:"plan_type"`
		Metered string `json:"metered_limit_name"`
		Name    string `json:"limit_name"`
		Limits  struct {
			Primary   eventWindow `json:"primary"`
			Secondary eventWindow `json:"secondary"`
		} `json:"rate_limits"`
		Credits struct {
			Has       *bool  `json:"has_credits"`
			Unlimited *bool  `json:"unlimited"`
			Balance   string `json:"balance"`
		} `json:"credits"`
	}
	if len(data) > 64<<10 || common.UnmarshalJsonStr(data, &event) != nil {
		return true // Never forward private events, even with an unknown format.
	}
	now := time.Now().Unix()
	u := PlanUsage{PlanType: planName(event.Plan)}
	limit := event.Metered
	if limit == "" {
		limit = event.Name
	}
	if limit == "" || strings.EqualFold(limit, "codex") {
		for _, w := range []eventWindow{event.Limits.Primary, event.Limits.Secondary} {
			if w.Used != nil {
				u.window(w.Minutes, *w.Used, w.ResetAt, now)
			}
		}
	}
	if c := event.Credits; c.Has != nil && c.Unlimited != nil {
		u.Credits = credits(*c.Has, *c.Unlimited, c.Balance)
	}
	a.remember(u, now)
	return true
}
