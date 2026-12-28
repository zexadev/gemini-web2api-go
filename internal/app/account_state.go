package app

import (
	"sort"
	"sync"
	"time"
)

// accountBlockCooldown is the default quarantine window when an account hits a
// non-transient account-level block (e.g. BardErrorInfo 1061, suspended Google
// account, consent wall, or region/Workspace Gemini unavailability).
const accountBlockCooldown = 30 * time.Minute

type accountBlockEntry struct {
	Reason string
	Detail string
	Until  time.Time
}

var (
	accountBlockMu sync.Mutex
	accountBlocked = map[int64]accountBlockEntry{}
)

// markAccountBlocked quarantines an account from pool selection for ttl so
// requests fail over immediately to other healthy accounts in the pool.
func markAccountBlocked(id int64, reason, detail string, ttl time.Duration) {
	if id <= 0 {
		return
	}
	if ttl <= 0 {
		ttl = accountBlockCooldown
	}
	accountBlockMu.Lock()
	accountBlocked[id] = accountBlockEntry{
		Reason: reason,
		Detail: truncate(detail, 200),
		Until:  time.Now().Add(ttl),
	}
	accountBlockMu.Unlock()
}

// clearAccountBlocked removes any active quarantine for an account (called on
// successful requests, cookie re-sync, or manual re-enable).
func clearAccountBlocked(id int64) {
	if id <= 0 {
		return
	}
	accountBlockMu.Lock()
	delete(accountBlocked, id)
	accountBlockMu.Unlock()
}

// accountBlockInfo returns the active quarantine entry for id, if any.
func accountBlockInfo(id int64) (accountBlockEntry, bool) {
	if id <= 0 {
		return accountBlockEntry{}, false
	}
	now := time.Now()
	accountBlockMu.Lock()
	defer accountBlockMu.Unlock()
	e, ok := accountBlocked[id]
	if !ok {
		return accountBlockEntry{}, false
	}
	if !e.Until.After(now) {
		delete(accountBlocked, id)
		return accountBlockEntry{}, false
	}
	return e, true
}

// blockedAccounts returns the set of currently quarantined account IDs.
func blockedAccounts() map[int64]bool {
	now := time.Now()
	accountBlockMu.Lock()
	defer accountBlockMu.Unlock()
	out := map[int64]bool{}
	for id, e := range accountBlocked {
		if !e.Until.After(now) {
			delete(accountBlocked, id)
			continue
		}
		out[id] = true
	}
	return out
}

type accountCoolingModel struct {
	Model string `json:"model"`
	Until int64  `json:"until"`
}

// accountCoolingModels returns active model downgrade / quota cooldowns for id.
func accountCoolingModels(id int64) []accountCoolingModel {
	if id <= 0 {
		return nil
	}
	now := time.Now()
	downgradeMu.Lock()
	defer downgradeMu.Unlock()
	var out []accountCoolingModel
	for k, until := range downgradeUntil {
		if k.accountID != id {
			continue
		}
		if !until.After(now) {
			delete(downgradeUntil, k)
			continue
		}
		out = append(out, accountCoolingModel{
			Model: k.model,
			Until: until.Unix(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Model < out[j].Model })
	return out
}

// accountStateSummary computes the structured lifecycle state for an account:
//   - "disabled"       : manually disabled (no active block or auth failure)
//   - "blocked"        : quarantined due to suspended/consent/region/1061 block
//   - "expired_cookie" : auth failures recorded (fail_count > 0)
//   - "quota_cooling"  : enabled, healthy, but one or more models in quota/downgrade cooldown
//   - "healthy"        : enabled, verified OK, no active cooldown or block
//   - "unknown"        : enabled, never verified OK yet
func accountStateSummary(a CookieAccount, blocked bool, cooling []accountCoolingModel) string {
	switch {
	case blocked:
		return "blocked"
	case a.FailCount > 0:
		return "expired_cookie"
	case a.Status != "enabled":
		return "disabled"
	case len(cooling) > 0:
		return "quota_cooling"
	case a.LastOkAt == 0:
		return "unknown"
	default:
		return "healthy"
	}
}
