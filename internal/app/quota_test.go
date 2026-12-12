package app

import (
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
