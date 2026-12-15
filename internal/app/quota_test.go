package app

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseQuotaBuckets(t *testing.T) {
	// Same real Ultra response (2026-12-02) as in tier_test.go.
	body := `[["wrb.fr","jSf9Qc","[6,[[241920,0,2,[[1796709877,411443000]],null,null,241920],[12000,0.25,1,[[1796198677,411282000]],null,null,12000]],false]",null,null,null,"generic"]]`
	now := time.Unix(1796198000, 0)
	tier, bs := parseQuotaBuckets(body, now)
	if tier != 6 || len(bs) != 2 {
		t.Fatalf("tier=%d buckets=%d", tier, len(bs))
	}
	// Sorted by kind: 5h first.
	if bs[0].Window != "5h" || bs[0].ResetsAt != 1796198677 || bs[0].ResetsIn != 677 || bs[0].UsedPercent != 25 || bs[0].Capacity != 12000 {
		t.Errorf("5h bucket wrong: %+v", bs[0])
	}
	if bs[1].Window != "weekly" || bs[1].Remaining != 241920 || bs[1].ResetsAt != 1796709877 {
		t.Errorf("weekly bucket wrong: %+v", bs[1])
	}
}

func TestParseQuotaBucketsEdgeCases(t *testing.T) {
	now := time.Unix(1796198000, 0)
	// Null remaining, unknown kind, reset time in the past: no panic; 0 / unknown / no resets_in.
	body := `[["wrb.fr","jSf9Qc","[1,[[null,1,9,[[1796100000,0]],null,null,600]],false]",null,null,null,"generic"]]`
	tier, bs := parseQuotaBuckets(body, now)
	if tier != 1 || len(bs) != 1 {
		t.Fatalf("tier=%d buckets=%d", tier, len(bs))
	}
	if bs[0].Remaining != 0 || bs[0].Window != "unknown" || bs[0].Kind != 9 || bs[0].ResetsIn != 0 || bs[0].ResetsAt != 1796100000 {
		t.Errorf("edge bucket wrong: %+v", bs[0])
	}
	// No payload / bucket too short: empty result.
	if tier, bs := parseQuotaBuckets(`[["wrb.fr","jSf9Qc",null,null,null,null,"generic"]]`, now); tier != 0 || len(bs) != 0 {
		t.Errorf("empty payload: tier=%d buckets=%d", tier, len(bs))
	}
	if _, bs := parseQuotaBuckets(`[["wrb.fr","jSf9Qc","[1,[[5,0.1]],false]",null,null,null,"generic"]]`, now); len(bs) != 0 {
		t.Errorf("short bucket should be skipped, got %+v", bs)
	}
}

// quotaViaHandler 让 fetchUsageFn 回给定的响应体，调一次 /admin/api/quota，返回测试账号那一项。
func quotaViaHandler(t *testing.T, body string) accountQuotaView {
	t.Helper()
	const cookie = "SAPISID=quota-handler-test; SID=x"
	id, err := accountAdd("quota-test", cookie, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = accountDelete(id) })
	invalidateXSRF(cookie)
	t.Cleanup(func() { invalidateXSRF(cookie) })
	xsrfMu.Lock()
	xsrfCache[xsrfKey(cookie, 0)] = xsrfEntry{token: "t", fetched: time.Now()}
	xsrfMu.Unlock()
	old := fetchUsageFn
	t.Cleanup(func() { fetchUsageFn = old })
	fetchUsageFn = func(string, string, string, string, int) (string, error) { return body, nil }

	rec := httptest.NewRecorder()
	handleAdminQuota(rec, httptest.NewRequest("GET", "/admin/api/quota", nil))
	var out struct {
		Accounts []accountQuotaView `json:"accounts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("status %d: %v", rec.Code, err)
	}
	for _, v := range out.Accounts {
		if v.ID == id {
			return v
		}
	}
	t.Fatalf("account %d missing from %s", id, rec.Body.String())
	return accountQuotaView{}
}

// Workspace 号（1007）、上游报错、格式不对都要带 error，不能返回一个看着正常的空列表。
func TestAdminQuotaErrors(t *testing.T) {
	ultra := `[["wrb.fr","jSf9Qc","[6,[[241920,0,2,[[1796709877,411443000]],null,null,241920],[12000,0.25,1,[[1796198677,411282000]],null,null,12000]],false]",null,null,null,"generic"]]`
	workspace := `[["wrb.fr","jSf9Qc",null,null,null,[7,null,[["type.googleapis.com/assistant.boq.bard.application.BardErrorInfo",[1007,null,"You don't have permission for this action. (1007)"]]]],"generic"]]`
	if v := quotaViaHandler(t, ultra); v.Error != "" || v.Tier != 6 || len(v.Buckets) != 2 {
		t.Fatalf("normal account: %+v", v)
	}
	if v := quotaViaHandler(t, workspace); v.Tier != tierWorkspace || !strings.Contains(v.Error, "Workspace") || len(v.Buckets) != 0 {
		t.Fatalf("workspace account: %+v", v)
	}
	for _, body := range []string{`[["wrb.fr","jSf9Qc",null,null,null,null,"generic"]]`, "<html>sorry</html>"} {
		if v := quotaViaHandler(t, body); v.Error == "" || len(v.Buckets) != 0 {
			t.Fatalf("no usage data should carry an error: %+v", v)
		}
	}
}
