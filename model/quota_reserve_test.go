package model

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
)

// Frozen model declarations from v1.0.0-rc.53 (0143253591179419b6a1a374ee8e350018dd6c66).
// Use the test DB's naming strategy for both revisions, including its unique
// table prefix. Do not derive the upgrade fixture from the new schema.
type rc53Token struct {
	Id                  int            `json:"id"`
	UserId              int            `json:"user_id" gorm:"index"`
	Key                 string         `json:"key" gorm:"type:varchar(128);uniqueIndex"`
	Status              int            `json:"status" gorm:"default:1"`
	Name                string         `json:"name" gorm:"index" `
	CreatedTime         int64          `json:"created_time" gorm:"bigint"`
	AccessedTime        int64          `json:"accessed_time" gorm:"bigint"`
	ExpiredTime         int64          `json:"expired_time" gorm:"bigint;default:-1"`
	RemainQuota         int            `json:"remain_quota" gorm:"default:0"`
	UnlimitedQuota      bool           `json:"unlimited_quota"`
	ModelLimitsEnabled  bool           `json:"model_limits_enabled"`
	ModelLimits         string         `json:"model_limits" gorm:"type:text"`
	AllowIps            *string        `json:"allow_ips" gorm:"default:''"`
	UsedQuota           int            `json:"used_quota" gorm:"default:0"`
	Group               string         `json:"group" gorm:"default:''"`
	CrossGroupRetry     bool           `json:"cross_group_retry"`
	AutoGroups          string         `json:"-" gorm:"type:text"`
	DeletedAt           gorm.DeletedAt `gorm:"index"`
	AllowUserQuotaQuery bool           `json:"allow_user_quota_query"`
	CacheExpiresAt      int64          `json:"-" gorm:"-"`
	CacheMAC            string         `json:"-" gorm:"-"`
}

func (rc53Token) TableName(namer schema.Namer) string { return namer.TableName("Token") }

type rc53Midjourney struct {
	Id               int    `json:"id"`
	Code             int    `json:"code"`
	UserId           int    `json:"user_id" gorm:"index"`
	Action           string `json:"action" gorm:"type:varchar(40);index"`
	MjId             string `json:"mj_id" gorm:"index"`
	Prompt           string `json:"prompt"`
	PromptEn         string `json:"prompt_en"`
	Description      string `json:"description"`
	State            string `json:"state"`
	SubmitTime       int64  `json:"submit_time" gorm:"index"`
	StartTime        int64  `json:"start_time" gorm:"index"`
	FinishTime       int64  `json:"finish_time" gorm:"index"`
	ImageUrl         string `json:"image_url"`
	VideoUrl         string `json:"video_url"`
	VideoUrls        string `json:"video_urls"`
	Status           string `json:"status" gorm:"type:varchar(20);index"`
	Progress         string `json:"progress" gorm:"type:varchar(30);index"`
	FailReason       string `json:"fail_reason"`
	ChannelId        int    `json:"channel_id"`
	Quota            int    `json:"quota"`
	Buttons          string `json:"buttons"`
	Properties       string `json:"properties"`
	TokenId          int    `json:"-" gorm:"default:0"`
	BillingChannelId int    `json:"-" gorm:"default:0"`
}

func (rc53Midjourney) TableName(namer schema.Namer) string { return namer.TableName("Midjourney") }

func TestTokenRollingQuotaDatabaseMatrix(t *testing.T) {
	for _, dialect := range []common.DatabaseType{common.DatabaseTypeSQLite, common.DatabaseTypeMySQL, common.DatabaseTypePostgreSQL} {
		t.Run(string(dialect), func(t *testing.T) {
			var driver gorm.Dialector
			versionSQL := "SELECT version()"
			switch dialect {
			case common.DatabaseTypeSQLite:
				driver = sqlite.Open(filepath.Join(t.TempDir(), "quota.db") + "?_pragma=busy_timeout(30000)&_pragma=journal_mode(WAL)&_txlock=immediate")
				versionSQL = "SELECT sqlite_version()"
			case common.DatabaseTypeMySQL:
				dsn := os.Getenv("TEST_MYSQL_DSN")
				if dsn == "" {
					t.Skip("TEST_MYSQL_DSN is not configured")
				}
				driver = mysql.Open(dsn)
			case common.DatabaseTypePostgreSQL:
				dsn := os.Getenv("TEST_POSTGRES_DSN")
				if dsn == "" {
					t.Skip("TEST_POSTGRES_DSN is not configured")
				}
				driver = postgres.Open(dsn)
			}
			prefix := fmt.Sprintf("roll_%d_", time.Now().UnixNano())
			db, err := gorm.Open(driver, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: prefix}})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
			oldDB, oldDialect := DB, common.MainDatabaseType()
			DB = db
			common.SetMainDatabaseType(dialect)
			initCol()
			t.Cleanup(func() {
				DB = oldDB
				common.SetMainDatabaseType(oldDialect)
				initCol()
			})
			var version string
			require.NoError(t, db.Raw(versionSQL).Scan(&version).Error)
			t.Logf("database version: %s", version)
			tables := []any{&Token{}, &Midjourney{}, &TokenQuotaEvent{}}
			for _, table := range tables {
				require.False(t, db.Migrator().HasTable(table))
			}
			t.Cleanup(func() { require.NoError(t, db.Migrator().DropTable(tables...)) })

			// Independently create a fresh schema and a populated rc.53 schema.
			for range 2 {
				require.NoError(t, db.AutoMigrate(tables...))
			}
			require.True(t, db.Migrator().HasColumn(&Token{}, "rolling_limits"))
			require.True(t, db.Migrator().HasColumn(&Midjourney{}, "token_quota_event_id"))
			require.True(t, db.Migrator().HasTable(&TokenQuotaEvent{}))
			require.NoError(t, db.Migrator().DropTable(tables...))
			require.NoError(t, db.AutoMigrate(&rc53Token{}, &rc53Midjourney{}))
			require.False(t, db.Migrator().HasColumn(&Token{}, "rolling_limits"))
			require.False(t, db.Migrator().HasColumn(&Midjourney{}, "token_quota_event_id"))
			require.False(t, db.Migrator().HasTable(&TokenQuotaEvent{}))
			legacy := rc53Token{UserId: 1, Key: "fixture-rc53", RemainQuota: 321, UsedQuota: 42, CrossGroupRetry: true}
			require.NoError(t, db.Create(&legacy).Error)
			mj := &rc53Midjourney{TokenId: legacy.Id, Quota: 7}
			require.NoError(t, db.Create(mj).Error)
			for range 2 {
				require.NoError(t, db.AutoMigrate(tables...))
			}
			saved := getTokenFromDB(t, legacy.Id)
			assert.Equal(t, legacy.Key, saved.Key)
			assert.Equal(t, 321, saved.RemainQuota)
			assert.Equal(t, 42, saved.UsedQuota)
			assert.True(t, saved.CrossGroupRetry)
			assert.Empty(t, saved.RollingLimits)
			for _, item := range tables {
				stmt := &gorm.Statement{DB: db}
				require.NoError(t, stmt.Parse(item))
				for _, index := range stmt.Schema.ParseIndexes() {
					require.True(t, db.Migrator().HasIndex(item, index.Name), "missing index %s", index.Name)
				}
			}
			// This insert must fail. Do not dump even the synthetic key in CI.
			silent := db.Session(&gorm.Session{Logger: logger.Discard})
			require.Error(t, silent.Create(&Token{UserId: legacy.UserId, Key: legacy.Key}).Error, "keys must remain unique")
			var oldTask Midjourney
			require.NoError(t, db.First(&oldTask, mj.Id).Error)
			assert.Equal(t, 7, oldTask.Quota)
			assert.Equal(t, legacy.Id, oldTask.TokenId)
			assert.Zero(t, oldTask.TokenQuotaEventID)
			id, err := ReserveRollingQuota(legacy.Id, 0, 1000)
			require.NoError(t, err)
			require.Zero(t, id)
			t.Log("fresh and rc.53 schema: two migrations each, indexes, uniqueness, key, quotas, retry flag and task preserved")

			a := createReserveTestToken(t, 300)
			b := createReserveTestToken(t, 300)
			require.Equal(t, a.UserId, b.UserId)
			require.NoError(t, a.SetQuotaLimits(TokenQuotaLimits{FiveHours: 40, Day: 70, Week: 90, Month: 100}))
			require.NoError(t, a.Update())
			require.NoError(t, b.SetQuotaLimits(TokenQuotaLimits{Month: 200}))
			require.NoError(t, b.Update())
			// The lower bound of every rolling window is exclusive.
			now := common.GetTimestamp()
			for i, age := range []int64{10, 5 * rollingHour, rollingDay, 7 * rollingDay, 30 * rollingDay} {
				require.NoError(t, db.Create(&TokenQuotaEvent{TokenID: a.Id, Amount: int64(1 << i), OccurredAt: now - age}).Error)
			}
			usage, err := rollingUsage(db, []int{a.Id, b.Id}, now, 0, 30*rollingDay)
			require.NoError(t, err)
			require.Equal(t, TokenQuotaLimits{1, 3, 7, 15}, usage[a.Id])
			require.Zero(t, usage[b.Id])
			usage, err = rollingUsage(db, []int{a.Id}, now-1, 0, 30*rollingDay)
			require.NoError(t, err)
			assert.Equal(t, TokenQuotaLimits{3, 7, 15, 31}, usage[a.Id])
			require.NoError(t, DeleteExpiredTokenQuotaEvents(now))
			var count int64
			require.NoError(t, db.Model(&TokenQuotaEvent{}).Count(&count).Error)
			require.EqualValues(t, 4, count)
			for _, tc := range []struct {
				limits TokenQuotaLimits
				window string
			}{
				{TokenQuotaLimits{FiveHours: 1}, "5h"},
				{TokenQuotaLimits{Day: 3}, "24h"},
				{TokenQuotaLimits{Week: 7}, "7d"},
				{TokenQuotaLimits{FiveHours: 99, Month: 15}, "30d"},
			} {
				require.NoError(t, a.SetQuotaLimits(tc.limits))
				require.NoError(t, a.Update())
				_, err := ReserveRollingQuota(a.Id, 0, 1)
				var exceeded *RollingQuotaExceeded
				require.ErrorAs(t, err, &exceeded)
				assert.Equal(t, tc.window, exceeded.Window)
			}
			// Ten concurrent charges of 50 may reserve exactly four on B.
			var wg sync.WaitGroup
			start := make(chan struct{})
			type admission struct {
				id  int64
				err error
			}
			results := make(chan admission, 10)
			for range cap(results) {
				wg.Go(func() {
					<-start
					id, err := ReserveRollingQuota(b.Id, 0, 50)
					results <- admission{id, err}
				})
			}
			close(start)
			wg.Wait()
			close(results)
			var accepted []int64
			for result := range results {
				var exceeded *RollingQuotaExceeded
				if errors.As(result.err, &exceeded) {
					assert.Equal(t, "30d", exceeded.Window)
					continue
				}
				require.NoError(t, result.err)
				accepted = append(accepted, result.id)
			}
			require.Len(t, accepted, 4)
			t.Log("concurrent admissions: 4 of 10 at 50 units, 6 denied against a 200-unit limit")
			require.NoError(t, SetRollingQuota(a.Id, accepted[0], 0))
			usage, err = TokenQuotaUsage([]int{a.Id, b.Id})
			require.NoError(t, err)
			assert.EqualValues(t, 15, usage[a.Id].Month)
			assert.EqualValues(t, 200, usage[b.Id].Month)
			for range 2 {
				require.NoError(t, SetRollingQuota(b.Id, accepted[0], 10))
				require.NoError(t, SetRollingQuota(b.Id, accepted[1], 0))
			}
			id, err = ReserveRollingQuota(b.Id, accepted[2], 140)
			require.NoError(t, err)
			assert.Equal(t, accepted[2], id)
			usage, err = TokenQuotaUsage([]int{b.Id})
			require.NoError(t, err)
			assert.EqualValues(t, 200, usage[b.Id].Month)
			assert.Equal(t, 300, getTokenFromDB(t, b.Id).RemainQuota, "reservations do not mint or spend lifetime quota")

			// Repricing and refunding yesterday's task cannot alter the
			// newer debits in the shorter windows.
			require.NoError(t, db.Model(&TokenQuotaEvent{}).Where("id = ?", id).Update("occurred_at", now-rollingDay).Error)
			require.NoError(t, ZeroPendingTaskQuota(b.Id, id))
			usage, err = TokenQuotaUsage([]int{b.Id})
			require.NoError(t, err)
			assert.Equal(t, TokenQuotaLimits{60, 60, 60, 60}, usage[b.Id])
			require.NoError(t, SetRollingQuota(b.Id, id, 35))
			usage, err = TokenQuotaUsage([]int{b.Id})
			require.NoError(t, err)
			assert.Equal(t, TokenQuotaLimits{60, 60, 95, 95}, usage[b.Id])
			require.NoError(t, SetRollingQuota(b.Id, id, 0))
			usage, err = TokenQuotaUsage([]int{b.Id})
			require.NoError(t, err)
			assert.Equal(t, TokenQuotaLimits{60, 60, 60, 60}, usage[b.Id])
		})
	}
}

func TestTokenRollingQuotaCache(t *testing.T) {
	truncateTables(t)
	useUserCacheMiniRedis(t)
	token := createReserveTestToken(t, 100)
	require.NoError(t, token.SetQuotaLimits(TokenQuotaLimits{FiveHours: 42}))
	require.NoError(t, DB.Model(&token).Update("rolling_limits", token.RollingLimits).Error)
	_, err := cacheInitToken(token)
	require.NoError(t, err)
	cached, err := cacheGetTokenByKey(token.Key)
	require.NoError(t, err)
	assert.Equal(t, token.RollingLimits, cached.RollingLimits)
	require.NoError(t, token.SetQuotaLimits(TokenQuotaLimits{}))
	require.NoError(t, token.Update())
	fresh, err := GetTokenByKey(token.Key, false)
	require.NoError(t, err)
	assert.Empty(t, fresh.RollingLimits)
}

func createReserveTestUser(t *testing.T, quota int) User {
	t.Helper()
	user := User{
		Username:    "reserve-user-" + common.GetRandomString(6),
		Password:    "unused-password-hash",
		Role:        common.RoleCommonUser,
		Status:      common.UserStatusEnabled,
		Group:       "default",
		AuthVersion: 1,
		Quota:       quota,
		AffCode:     "reserve-aff-" + common.GetRandomString(8),
	}
	require.NoError(t, DB.Create(&user).Error)
	return user
}

func createReserveTestToken(t *testing.T, remainQuota int) Token {
	t.Helper()
	token := Token{
		UserId:      1,
		Key:         "reserve-token-" + common.GetRandomString(8),
		Name:        "reserve-test",
		Status:      common.TokenStatusEnabled,
		ExpiredTime: -1,
		RemainQuota: remainQuota,
	}
	require.NoError(t, token.Insert())
	return token
}

func getUserQuotaFromDB(t *testing.T, id int) int {
	t.Helper()
	var user User
	require.NoError(t, DB.Select("quota").First(&user, id).Error)
	return user.Quota
}

func getTokenFromDB(t *testing.T, id int) Token {
	t.Helper()
	var token Token
	require.NoError(t, DB.First(&token, id).Error)
	return token
}

func resetBatchUpdateTestState(t *testing.T) {
	t.Helper()
	oldBatchEnabled := common.BatchUpdateEnabled
	common.BatchUpdateEnabled = false
	for i := range BatchUpdateTypeCount {
		batchUpdateLocks[i].Lock()
		batchUpdateStores[i] = make(map[int]int)
		batchUpdateLocks[i].Unlock()
	}
	t.Cleanup(func() {
		common.BatchUpdateEnabled = oldBatchEnabled
		for i := range BatchUpdateTypeCount {
			batchUpdateLocks[i].Lock()
			batchUpdateStores[i] = make(map[int]int)
			batchUpdateLocks[i].Unlock()
		}
	})
}

func TestTryReserveQuotaWithoutRedis(t *testing.T) {
	truncateTables(t)
	resetBatchUpdateTestState(t)

	user := createReserveTestUser(t, 100)
	reserved, err := TryReserveUserQuota(user.Id, 60)
	require.NoError(t, err)
	assert.True(t, reserved)
	assert.Equal(t, 40, getUserQuotaFromDB(t, user.Id))

	reserved, err = TryReserveUserQuota(user.Id, 41)
	require.NoError(t, err)
	assert.False(t, reserved)
	assert.Equal(t, 40, getUserQuotaFromDB(t, user.Id))

	token := createReserveTestToken(t, 80)
	reserved, err = TryReserveTokenQuota(token.Id, token.Key, 25, false)
	require.NoError(t, err)
	assert.True(t, reserved)
	reloaded := getTokenFromDB(t, token.Id)
	assert.Equal(t, 55, reloaded.RemainQuota)
	assert.Equal(t, 25, reloaded.UsedQuota)

	reserved, err = TryReserveTokenQuota(token.Id, token.Key, 56, false)
	require.NoError(t, err)
	assert.False(t, reserved)
	assert.Equal(t, 55, getTokenFromDB(t, token.Id).RemainQuota)
}

func TestRedisBatchReserveNeverFallsBackToStaleDatabaseBalance(t *testing.T) {
	truncateTables(t)
	resetBatchUpdateTestState(t)
	useUserCacheMiniRedis(t)
	common.BatchUpdateEnabled = true

	user := createReserveTestUser(t, 10)
	reserved, err := TryReserveUserQuota(user.Id, 8)
	require.NoError(t, err)
	assert.True(t, reserved)
	assert.Equal(t, 10, getUserQuotaFromDB(t, user.Id), "batch delta is not flushed yet")

	reserved, err = TryReserveUserQuota(user.Id, 3)
	require.NoError(t, err)
	assert.False(t, reserved, "stale DB balance must not authorize a second spend")
	cachedUser, err := GetUserCache(user.Id)
	require.NoError(t, err)
	assert.Equal(t, 2, cachedUser.Quota)

	token := createReserveTestToken(t, 9)
	reserved, err = TryReserveTokenQuota(token.Id, token.Key, 7, false)
	require.NoError(t, err)
	assert.True(t, reserved)
	reserved, err = TryReserveTokenQuota(token.Id, token.Key, 3, false)
	require.NoError(t, err)
	assert.False(t, reserved)
	assert.Equal(t, 9, getTokenFromDB(t, token.Id).RemainQuota)

	batchUpdate()
	assert.Equal(t, 2, getUserQuotaFromDB(t, user.Id))
	reloadedToken := getTokenFromDB(t, token.Id)
	assert.Equal(t, 2, reloadedToken.RemainQuota)
	assert.Equal(t, 7, reloadedToken.UsedQuota)
}

func TestBatchUpdateAccumulatesTwoMaximumRequestCharges(t *testing.T) {
	truncateTables(t)
	resetBatchUpdateTestState(t)
	common.BatchUpdateEnabled = true

	user := createReserveTestUser(t, common.MaxQuota*2+100)
	require.NoError(t, DecreaseUserQuota(user.Id, common.MaxQuota, false))
	require.NoError(t, DecreaseUserQuota(user.Id, common.MaxQuota, false))

	batchUpdate()
	assert.Equal(t, 100, getUserQuotaFromDB(t, user.Id))
}

func TestBatchUpdateAccumulatorSaturatesOverflow(t *testing.T) {
	resetBatchUpdateTestState(t)

	addNewRecord(BatchUpdateTypeUserQuota, 1, math.MaxInt)
	addNewRecord(BatchUpdateTypeUserQuota, 1, 1)
	batchUpdateLocks[BatchUpdateTypeUserQuota].Lock()
	assert.Equal(t, math.MaxInt, batchUpdateStores[BatchUpdateTypeUserQuota][1])
	batchUpdateLocks[BatchUpdateTypeUserQuota].Unlock()

	batchUpdateLocks[BatchUpdateTypeUserQuota].Lock()
	batchUpdateStores[BatchUpdateTypeUserQuota] = make(map[int]int)
	batchUpdateLocks[BatchUpdateTypeUserQuota].Unlock()
	addNewRecord(BatchUpdateTypeUserQuota, 1, math.MinInt)
	addNewRecord(BatchUpdateTypeUserQuota, 1, -1)
	batchUpdateLocks[BatchUpdateTypeUserQuota].Lock()
	assert.Equal(t, math.MinInt, batchUpdateStores[BatchUpdateTypeUserQuota][1])
	batchUpdateLocks[BatchUpdateTypeUserQuota].Unlock()
}

func TestReserveFallsBackToDatabaseWhenRedisIsUnavailable(t *testing.T) {
	truncateTables(t)
	resetBatchUpdateTestState(t)
	server := useUserCacheMiniRedis(t)

	user := createReserveTestUser(t, 20)
	require.NoError(t, populateUserCache(user))
	server.Close()

	// Redis 故障时降级为数据库条件更新：服务保持可用且不会超扣。
	reserved, err := TryReserveUserQuota(user.Id, 5)
	require.NoError(t, err)
	assert.True(t, reserved)
	assert.Equal(t, 15, getUserQuotaFromDB(t, user.Id))

	reserved, err = TryReserveUserQuota(user.Id, 16)
	require.NoError(t, err)
	assert.False(t, reserved)
	assert.Equal(t, 15, getUserQuotaFromDB(t, user.Id))
}

func TestSynchronousReserveCompensatesCacheWhenPersistenceFails(t *testing.T) {
	truncateTables(t)
	resetBatchUpdateTestState(t)
	useUserCacheMiniRedis(t)

	user := createReserveTestUser(t, 10)
	require.NoError(t, populateUserCache(user))
	require.NoError(t, DB.Delete(&user).Error)

	reserved, err := TryReserveUserQuota(user.Id, 6)
	assert.False(t, reserved)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
	cached, cacheErr := cacheGetUserBase(user.Id)
	require.NoError(t, cacheErr)
	assert.Equal(t, 10, cached.Quota)

	token := createReserveTestToken(t, 12)
	_, err = GetTokenByKey(token.Key, true)
	require.NoError(t, err)
	require.NoError(t, DB.Delete(&token).Error)
	reserved, err = TryReserveTokenQuota(token.Id, token.Key, 7, false)
	assert.False(t, reserved)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
	cachedToken, cacheErr := cacheGetTokenByKey(token.Key)
	require.NoError(t, cacheErr)
	assert.Equal(t, 12, cachedToken.RemainQuota)
	assert.Zero(t, cachedToken.UsedQuota)
}

func TestTokenCacheInitPreservesLiveQuotaAndFenceBlocksStaleSnapshot(t *testing.T) {
	truncateTables(t)
	resetBatchUpdateTestState(t)
	server := useUserCacheMiniRedis(t)

	token := createReserveTestToken(t, 100)
	loaded, err := GetTokenByKey(token.Key, true)
	require.NoError(t, err)
	stale := *loaded

	result, err := cacheApplyTokenQuotaDelta(token.Id, token.Key, -70)
	require.NoError(t, err)
	require.Equal(t, cacheQuotaOK, result)

	// 已存在的哈希只刷新 TTL：数据库快照不得覆盖已被原子预扣的余额。
	code, err := cacheInitToken(stale)
	require.NoError(t, err)
	assert.Equal(t, 2, code)
	cached, err := cacheGetTokenByKey(token.Key)
	require.NoError(t, err)
	assert.Equal(t, 30, cached.RemainQuota)

	// 变更期间：fence 删除缓存并拦截并发读者手中的过期快照。
	require.NoError(t, invalidateTokenCacheForMutation(token.Key))
	code, err = cacheInitToken(stale)
	require.NoError(t, err)
	assert.Zero(t, code, "the pre-mutation snapshot must not be published while fenced")
	_, err = cacheGetTokenByKey(token.Key)
	assert.Error(t, err)

	// fence 过期后可重新从数据库水合。
	server.FastForward(time.Duration(tokenCacheFenceSeconds+1) * time.Second)
	fresh, err := GetTokenByKey(token.Key, false)
	require.NoError(t, err)
	assert.Equal(t, 100, fresh.RemainQuota)
	cached, err = cacheGetTokenByKey(token.Key)
	require.NoError(t, err)
	assert.Equal(t, 100, cached.RemainQuota)
}
