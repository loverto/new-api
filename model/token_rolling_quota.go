package model

import (
	"errors"
	"fmt"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

// Limits and usage are in the same integer units as Token.RemainQuota.
// A zero limit disables only that window, independently of UnlimitedQuota.
type TokenQuotaLimits struct {
	FiveHours int64 `json:"5h"`
	Day       int64 `json:"24h"`
	Week      int64 `json:"7d"`
	Month     int64 `json:"30d"`
}

func (q TokenQuotaLimits) valid() bool {
	return min(q.FiveHours, q.Day, q.Week, q.Month) >= 0 &&
		max(q.FiveHours, q.Day, q.Week, q.Month) <= common.MaxWalletQuota
}

func (token *Token) SetQuotaLimits(limits TokenQuotaLimits) error {
	if !limits.valid() {
		return errors.New("invalid rolling quota limits")
	}
	if limits == (TokenQuotaLimits{}) {
		token.RollingLimits = ""
		return nil
	}
	raw, err := common.Marshal(limits)
	if err != nil {
		return err
	}
	token.RollingLimits = string(raw)
	return nil
}

func (token *Token) GetQuotaLimits() (TokenQuotaLimits, error) {
	var limits TokenQuotaLimits
	if token.RollingLimits == "" {
		return limits, nil
	}
	if err := common.UnmarshalJsonStr(token.RollingLimits, &limits); err != nil ||
		!limits.valid() || limits == (TokenQuotaLimits{}) {
		return TokenQuotaLimits{}, errors.New("invalid stored rolling quota limits")
	}
	return limits, nil
}

// One row per charged request, not per attempt or window. A reservation and
// its eventual settlement share the admission timestamp. Never store a key,
// request payload or user-supplied request ID in the ledger.
type TokenQuotaEvent struct {
	ID         int64 `gorm:"primaryKey;autoIncrement"`
	TokenID    int   `gorm:"not null;index:,composite:token_window,priority:1"`
	OccurredAt int64 `gorm:"not null;index:,composite:token_window,priority:2;index"`
	Amount     int64 `gorm:"not null"`
}

const (
	rollingHour = 3600
	rollingDay  = 24 * rollingHour
)

type RollingQuotaExceeded struct {
	Window string
}

func (e *RollingQuotaExceeded) Error() string {
	return fmt.Sprintf("token rolling quota exceeded (%s)", e.Window)
}

// TokenQuotaUsage queries a whole page in one pass. It intentionally reads
// the primary DB, not the optional, separately retained consumption logs.
func TokenQuotaUsage(tokenIDs []int) (map[int]TokenQuotaLimits, error) {
	return rollingUsage(DB, tokenIDs, common.GetTimestamp(), 0, 30*rollingDay)
}

func rollingUsage(db *gorm.DB, tokenIDs []int, now, exclude, lookback int64) (map[int]TokenQuotaLimits, error) {
	usage := make(map[int]TokenQuotaLimits, len(tokenIDs))
	if len(tokenIDs) == 0 {
		return usage, nil
	}
	var rows []struct {
		TokenID int
		Hours5  int64
		Hours24 int64
		Days7   int64
		Days30  int64
	}
	q := db.Model(&TokenQuotaEvent{}).
		Where("token_id IN ? AND occurred_at > ?", tokenIDs, now-lookback)
	if exclude > 0 {
		q = q.Where("id <> ?", exclude)
	}
	err := q.Select(`token_id,
		SUM(CASE WHEN occurred_at > ? THEN amount ELSE 0 END) AS hours5,
		SUM(CASE WHEN occurred_at > ? THEN amount ELSE 0 END) AS hours24,
		SUM(CASE WHEN occurred_at > ? THEN amount ELSE 0 END) AS days7,
		SUM(amount) AS days30`, now-5*rollingHour, now-rollingDay, now-7*rollingDay).
		Group("token_id").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		usage[row.TokenID] = TokenQuotaLimits{row.Hours5, row.Hours24, row.Days7, row.Days30}
	}
	return usage, nil
}

// ReserveRollingQuota serializes admission on the token row, including when
// there are no prior events. A retry raises the SAME hold to its new total.
// Do not defer these writes to the wallet batch queue or a process-local cache.
func ReserveRollingQuota(tokenID int, eventID int64, amount int) (int64, error) {
	if tokenID <= 0 || eventID < 0 || amount < 0 {
		return 0, errors.New("invalid rolling quota reservation")
	}
	err := DB.Transaction(func(tx *gorm.DB) error {
		// SQLite ignores FOR UPDATE. Acquire the writer slot before reading
		// even on connections not using the default BEGIN IMMEDIATE DSN.
		if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
			if err := tx.Model(&Token{}).Where("id = ?", tokenID).UpdateColumn("rolling_limits", gorm.Expr("rolling_limits")).Error; err != nil {
				return err
			}
		}
		var token Token
		if err := lockForUpdate(tx).Select("id", "rolling_limits").Take(&token, tokenID).Error; err != nil {
			return err
		}
		limits, err := token.GetQuotaLimits()
		if err != nil {
			return err
		}
		if limits == (TokenQuotaLimits{}) && eventID == 0 {
			return nil
		}
		now := common.GetTimestamp()
		// Only scan as far back as the longest active window on admission.
		lookback := int64(5 * rollingHour)
		switch {
		case limits.Month > 0:
			lookback = 30 * rollingDay
		case limits.Week > 0:
			lookback = 7 * rollingDay
		case limits.Day > 0:
			lookback = rollingDay
		}
		totals, err := rollingUsage(tx, []int{tokenID}, now, eventID, lookback)
		if err != nil {
			return err
		}
		used := totals[tokenID]
		for _, w := range []struct {
			name        string
			limit, used int64
		}{
			{"5h", limits.FiveHours, used.FiveHours},
			{"24h", limits.Day, used.Day},
			{"7d", limits.Week, used.Week},
			{"30d", limits.Month, used.Month},
		} {
			if w.limit > 0 && (w.used >= w.limit || int64(amount) > w.limit-w.used) {
				return &RollingQuotaExceeded{Window: w.name}
			}
		}
		if eventID != 0 {
			result := tx.Model(&TokenQuotaEvent{}).
				Where("id = ? AND token_id = ? AND amount < ?", eventID, tokenID, amount).
				Update("amount", amount)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return errors.New("rolling quota reservation no longer available")
			}
			return nil
		}
		event := TokenQuotaEvent{TokenID: tokenID, OccurredAt: now, Amount: int64(amount)}
		if err := tx.Create(&event).Error; err != nil {
			return err
		}
		eventID = event.ID
		return nil
	})
	if err != nil {
		return 0, err
	}
	return eventID, nil
}

// SetRollingQuota records incurred usage even when a streamed response cost
// more than its estimate. A refund cancels the original debit, never a newer
// request in another window. Repeating a settlement cannot add another charge.
func SetRollingQuota(tokenID int, eventID int64, amount int) error {
	return setRollingQuota(tokenID, eventID, amount, false)
}

// ZeroPendingTaskQuota keeps the original time and event ID when a submitted
// task currently costs zero but can still be repriced by its completion.
func ZeroPendingTaskQuota(tokenID int, eventID int64) error {
	return setRollingQuota(tokenID, eventID, 0, true)
}

func setRollingQuota(tokenID int, eventID int64, amount int, keepZero bool) error {
	if eventID == 0 {
		return nil
	}
	if tokenID <= 0 || eventID < 0 || amount < 0 {
		return errors.New("invalid rolling quota settlement")
	}
	q := DB.Where("id = ? AND token_id = ?", eventID, tokenID)
	if amount == 0 && !keepZero {
		return q.Delete(&TokenQuotaEvent{}).Error
	}
	return q.Model(&TokenQuotaEvent{}).Update("amount", amount).Error
}

func DeleteExpiredTokenQuotaEvents(now int64) error {
	return DB.Where("occurred_at <= ?", now-30*rollingDay).Delete(&TokenQuotaEvent{}).Error
}
