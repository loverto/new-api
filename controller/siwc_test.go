package controller

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/channel/siwc"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestSIWCCallbackBindsStateAndClient(t *testing.T) {
	const redirect = "http://127.0.0.1:1455/auth/callback"
	login := siwcLogin{redirect: redirect, clientID: siwc.DynamicClient, auth: &siwc.Authorization{State: "pending"}}
	for _, suffix := range []string{
		"?code=code&client_id=issued&state=wrong",
		"?code=code&state=pending",
		"?code=code&client_id=dynamic_agent_client&state=pending",
		"?code=code&client_id=issued&state=pending&state=pending",
		"?error=access_denied&state=pending",
	} {
		_, _, err := parseSIWCCallback(redirect+suffix, login)
		assert.Error(t, err)
	}
	code, client, err := parseSIWCCallback(redirect+"?code=code&client_id=issued&state=pending", login)
	require.NoError(t, err)
	assert.Equal(t, "code", code)
	assert.Equal(t, "issued", client)
	login.clientID = client
	_, _, err = parseSIWCCallback(redirect+"?code=code&client_id=changed&state=pending", login)
	assert.Error(t, err)
	_, client, err = parseSIWCCallback(redirect+"?code=code&state=pending", login)
	require.NoError(t, err)
	assert.Equal(t, "issued", client)
}

func TestSIWCChannelUsage(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "channels.db")), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	old := model.DB
	model.DB = db
	t.Cleanup(func() {
		model.DB = old
		require.NoError(t, sqlDB.Close())
	})
	require.NoError(t, db.AutoMigrate(&model.Channel{}))
	channel := model.Channel{Type: constant.ChannelTypeSIWC, Status: common.ChannelStatusManuallyDisabled, UsedQuota: 1234}
	require.NoError(t, db.Create(&channel).Error)
	query := func(role int) map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/channel/1/siwc/usage", nil)
		c.Params = gin.Params{{Key: "id", Value: strconv.Itoa(channel.Id)}}
		c.Set("role", role)
		GetSIWCChannelUsage(c)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		assert.NotContains(t, rec.Body.String(), "private-")
		var body struct {
			Success bool           `json:"success"`
			Data    map[string]any `json:"data"`
		}
		require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &body))
		assert.Equal(t, channel.Type == constant.ChannelTypeSIWC && !channel.ChannelInfo.IsMultiKey, body.Success)
		return body.Data
	}
	for _, tc := range []struct{ key, status string }{
		{"", "not_connected"},
		{`{"host_id":"private-host"}`, "not_connected"},
		{`{"host_id":"private-host","subject":"private-account","client_id":"private-client"}`, "reauthorize"},
		{`invalid-private-registration`, "reauthorize"},
	} {
		require.NoError(t, db.Model(&channel).UpdateColumn("key", tc.key).Error)
		assert.Equal(t, map[string]any{"status": tc.status, "used_quota": float64(1234)}, query(common.RoleRootUser))
	}

	cred := siwc.Credentials{
		HostID: "private-host", ClientID: "private-client", Subject: "private-account",
		AccessToken: "private-access", RefreshToken: "private-refresh", IDToken: "private-identity",
		Scope: "chatgpt.tokens.use.direct", ExpiresAt: time.Now().Add(time.Hour).Unix(),
		Profile: &siwc.Profile{Email: "owner@example.invalid", PlanType: "plus"},
	}
	save := func() {
		t.Helper()
		raw, err := common.Marshal(cred)
		require.NoError(t, err)
		channel.Key = string(raw)
		require.NoError(t, db.Save(&channel).Error)
	}
	save()
	expected := map[string]any{
		"status": "authorized", "email": "owner@example.invalid", "plan_type": "plus",
		"expires_at": float64(cred.ExpiresAt), "used_quota": float64(1234),
	}
	assert.Equal(t, expected, query(common.RoleRootUser))
	assert.Equal(t, "***@example.invalid", query(common.RoleAdminUser)["email"])
	observed := siwc.NewUsageObserver(channel.Id, cred.AccessToken)
	require.True(t, observed.ConsumePrivateEvent(`{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":25,"window_minutes":300}}}`))
	snapshot := query(common.RoleRootUser)
	assert.Equal(t, map[string]any{"remaining_percent": float64(75)}, snapshot["five_hour"])
	assert.NotEmpty(t, snapshot["observed_at"])
	assert.NotContains(t, snapshot, "weekly")
	assert.NotContains(t, snapshot, "credits")

	cred.AccessToken = "private-rotated"
	cred.ExpiresAt = time.Now().Add(-time.Minute).Unix()
	save()
	expected["expires_at"], expected["status"] = float64(cred.ExpiresAt), "refresh_pending"
	assert.Equal(t, expected, query(common.RoleRootUser))
	_, err = updateChannelBalance(&channel)
	require.Error(t, err)
	var saved model.Channel
	require.NoError(t, db.First(&saved, channel.Id).Error)
	assert.Equal(t, channel.Key, saved.Key, "reading usage must not refresh or rewrite the registration")
	assert.Equal(t, channel.Status, saved.Status)
	assert.Zero(t, saved.BalanceUpdatedTime)
	channel.ChannelInfo.IsMultiKey = true
	save()
	assert.Nil(t, query(common.RoleRootUser))
	channel.ChannelInfo.IsMultiKey = false
	channel.Type = constant.ChannelTypeCodex
	save()
	assert.Nil(t, query(common.RoleRootUser))
}
