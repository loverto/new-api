package siwc

import (
	"context"
	"net/mail"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
)

// Profile is the display-only subset of a verified ID token. It is not an
// entitlement check. In particular, never decode the access token for this.
type Profile struct {
	Email    string `json:"email,omitempty"`
	PlanType string `json:"plan_type,omitempty"`
}

func planName(value string) string {
	switch plan := strings.ToLower(strings.TrimSpace(value)); plan {
	case "free", "go", "plus", "pro", "prolite", "pro_lite", "team", "business", "enterprise", "edu", "education":
		return plan
	}
	return ""
}

func (p Profile) sanitized() Profile {
	p.PlanType = planName(p.PlanType)
	if addr, err := mail.ParseAddress(p.Email); err != nil || len(p.Email) > 254 || addr.Address != p.Email {
		p.Email = ""
	}
	return p
}

func verifiedProfile(id *oidc.IDToken, clientID string) Profile {
	var claims struct {
		Party         string `json:"azp"`
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
		Auth          struct {
			PlanType string `json:"chatgpt_plan_type"`
		} `json:"https://api.openai.com/auth"`
	}
	// Missing or malformed display fields must not break an authorized login.
	if id.Claims(&claims) != nil || ((claims.Party != "" || len(id.Audience) > 1) && claims.Party != clientID) {
		return Profile{}
	}
	p := Profile{PlanType: claims.Auth.PlanType}
	if claims.EmailVerified {
		p.Email = claims.Email
	}
	return p.sanitized()
}

// StoredProfile uses the snapshot from sign-in. Older registrations can
// supply a profile only if the retained ID token still verifies. Failure to
// read a profile does not invalidate a renewable inference session.
func (c Credentials) StoredProfile(ctx context.Context, keys oidc.KeySet) Profile {
	if c.Subject == "" || c.ClientID == "" || c.ClientID == DynamicClient {
		return Profile{}
	}
	if c.Profile != nil {
		return c.Profile.sanitized()
	}
	if c.IDToken == "" || keys == nil {
		return Profile{}
	}
	verifier := oidc.NewVerifier(Issuer, keys, &oidc.Config{ClientID: c.ClientID})
	id, err := verifier.Verify(ctx, c.IDToken)
	if err != nil || id.Subject != c.Subject {
		return Profile{}
	}
	return verifiedProfile(id, c.ClientID)
}
