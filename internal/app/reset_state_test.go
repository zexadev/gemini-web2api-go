package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestResetRuntimeState(t *testing.T) {
	// occupy a rate-limit slot and add a strict-model cooldown
	if ok, reason := trySlotAcquire(0); !ok {
		t.Fatalf("acquire slot: %s", reason)
	}
	downgradeMu.Lock()
	downgradeUntil[downgradeKey{accountID: 999, model: "X"}] = time.Now().Add(time.Hour)
	downgradeMu.Unlock()
	cleared := resetRuntimeState()
	if cleared["ratelimit_slots"] < 1 || cleared["strict_model_cooldowns"] < 1 {
		t.Fatalf("cleared = %+v", cleared)
	}
	if u := slotUsage(0); u.Inflight != 0 || u.RPM != 0 || u.RPH != 0 {
		t.Fatalf("slot not cleared: %+v", u)
	}
	if ids, _ := coolingAccounts(ModelConfig{Upstream: "X"}); len(ids) != 0 {
		t.Fatalf("cooldowns not cleared: %+v", ids)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/api/reset-state", nil)
	handleAdminResetState(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("handler: %d %s", rec.Code, rec.Body.String())
	}
}
