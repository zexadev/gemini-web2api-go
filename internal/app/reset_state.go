package app

import (
	"net/http"
	"time"
)

// resetRuntimeState clears in-memory state that otherwise survives until a
// process restart: per-IP rate-limit slots (windows and inflight counters) and
// strict-model downgrade cooldowns. It does not touch the DB/proxy/cookie/account
// configuration.
func resetRuntimeState() map[string]int {
	slotsMu.Lock()
	slotCount := len(slots)
	slots = map[int64]*ipSlot{}
	slotsMu.Unlock()

	downgradeMu.Lock()
	downgradeCount := len(downgradeUntil)
	downgradeUntil = map[downgradeKey]time.Time{}
	downgradeMu.Unlock()

	return map[string]int{
		"ratelimit_slots":        slotCount,
		"strict_model_cooldowns": downgradeCount,
	}
}

func handleAdminResetState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	cleared := resetRuntimeState()
	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "cleared": cleared})
}
