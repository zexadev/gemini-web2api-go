package app

// /admin/api/quota: the real quota buckets each enabled account sees on the Gemini web
// usage page (gemini.google.com/usage).
//
// The data comes from the existing jSf9Qc query in tier.go (the same RPC the usage page
// uses); this file only parses it and exposes it as JSON. Unlike /admin/api/video-quota,
// which estimates video counts from conversation history, these numbers are reported by Google.
//
// Bucket layout (observed 2026-12 on Ultra and Pro accounts):
//
//	[remaining, used_ratio, kind, [[reset_seconds, nanos]], null, null, capacity]
//
// kind 1 = 5-hour window, kind 2 = weekly window: within one account the kind-2 reset is
// always later, and the capacities match "refreshes every 5 h until a weekly cap".
//
// kind 6 = "extra usage" AI credits (seen 2026-12-15 on a free account as
// [15,0,6,null,null,[[now+24h,nanos],22],15]). The usage page knows three pool types,
// GXU_FIVE_HOURLY / GXU_WEEKLY / OVERAGE_CREDITS, and shows only a balance for the credits
// pool; 6 is the one without a window, so it is taken to be OVERAGE_CREDITS (the page uses
// names, not numbers). Its time at index 5 is always "now + 24 h", so it is not a reset time.
// For credits and for any kind not seen yet, only the remaining value is interpreted and the
// raw bucket is returned alongside.

import (
	"fmt"
	"math"
	"net/http"
	"sort"
	"time"
)

// fetchUsageFn can be replaced in tests.
var fetchUsageFn = fetchUsage

type quotaBucket struct {
	Window    string  `json:"window"` // "5h" | "weekly" | "overage_credits" | "unknown"
	Kind      int     `json:"kind"`
	Remaining float64 `json:"remaining"`
	// 下面几项只有 5h / 每周这两种有窗口的桶才填。
	Capacity    *float64 `json:"capacity,omitempty"`
	UsedRatio   *float64 `json:"used_ratio,omitempty"`
	UsedPercent *float64 `json:"used_percent,omitempty"`
	ResetsAt    int64    `json:"resets_at,omitempty"`
	ResetsIn    int64    `json:"resets_in_seconds,omitempty"`
	// 积分桶和没见过的类型带上原始数组，含义没对上的位置不替客户端解释。
	Raw []any `json:"raw,omitempty"`
}

type accountQuotaView struct {
	ID      int64         `json:"id"`
	Label   string        `json:"label"`
	Tier    int           `json:"tier"`
	Buckets []quotaBucket `json:"buckets"`
	Error   string        `json:"error,omitempty"`
}

func quotaWindowName(kind int) string {
	switch kind {
	case 1:
		return "5h"
	case 2:
		return "weekly"
	case 6:
		return "overage_credits"
	}
	return "unknown"
}

// parseQuotaBuckets parses a jSf9Qc response into the account tier and all buckets.
// A remaining value that JSPB omitted (null) counts as 0.
func parseQuotaBuckets(body string, now time.Time) (int, []quotaBucket) {
	tier := 0
	var out []quotaBucket
	for _, p := range wrbPayloads(body) {
		if len(p) == 0 {
			continue
		}
		if f, ok := p[0].(float64); ok && f > 0 && tier == 0 {
			tier = int(f)
		}
		if len(p) < 2 {
			continue
		}
		list, _ := p[1].([]any)
		for _, it := range list {
			b, _ := it.([]any)
			if len(b) < 4 {
				continue
			}
			remaining, _ := b[0].(float64)
			used, _ := b[1].(float64)
			kind, _ := b[2].(float64)
			var capacity float64
			if len(b) > 6 {
				capacity, _ = b[6].(float64)
			}
			q := quotaBucket{Window: quotaWindowName(int(kind)), Kind: int(kind), Remaining: remaining}
			if kind != 1 && kind != 2 {
				q.Raw = b
				out = append(out, q)
				continue
			}
			// 已用比例原样给；百分比保留两位，免得出现 0.8388120000000001。
			percent := math.Round(used*10000) / 100
			q.Capacity, q.UsedRatio, q.UsedPercent = &capacity, &used, &percent
			if ts, _ := b[3].([]any); len(ts) > 0 {
				if pair, _ := ts[0].([]any); len(pair) > 0 {
					if sec, _ := pair[0].(float64); sec > 0 {
						q.ResetsAt = int64(sec)
						if d := int64(sec) - now.Unix(); d > 0 {
							q.ResetsIn = d
						}
					}
				}
			}
			out = append(out, q)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Kind < out[j].Kind })
	return tier, out
}

func quotaFor(a CookieAccount, now time.Time) accountQuotaView {
	v := accountQuotaView{ID: a.ID, Label: accountDisplayName(&a), Buckets: []quotaBucket{}}
	var xsrfErr error
	err := viaSlot(a, func(proxyURL string) error {
		xsrf, err := getXSRF(a.Cookie, a.AuthUser, proxyURL)
		if err != nil || xsrf == "" {
			if err == nil {
				err = fmt.Errorf("no XSRF token")
			}
			xsrfErr = err
			return err
		}
		body, err := fetchUsageFn(a.Cookie, extractSAPISID(a.Cookie), xsrf, proxyURL, a.AuthUser)
		if err != nil {
			return err
		}
		// 先按 tier.go 的判据认档位：Workspace 号回 1007、上游报错或格式变了都拿不到档位，
		// 不这样判就会当成「没有额度桶」返回空列表、也不带 error。
		tier, err := parseTierPayload(body)
		if err != nil {
			return err
		}
		if tier == tierWorkspace {
			v.Tier = tier
			return fmt.Errorf("Workspace account: Gemini does not report usage limits for it (jSf9Qc 1007)")
		}
		v.Tier, v.Buckets = parseQuotaBuckets(body, now)
		if v.Buckets == nil {
			v.Buckets = []quotaBucket{}
		}
		return nil
	})
	if err != nil {
		v.Error = err.Error()
		// 跟 /admin/api/video-quota 同一个判据：抓 /app 失败且确实是登录态的问题才说 not signed in，
		// 断网、出口被拦、代理池没有可用出口照原样报，免得让人去换一个其实没问题的号。
		if xsrfErrBlamesCookie(xsrfErr) && !loginRedirectWhileAlive(a.ID, xsrfErr) {
			v.Error = "not signed in: " + v.Error
		}
	}
	return v
}

func handleAdminQuota(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	out := []accountQuotaView{}
	for _, a := range accountList() {
		if a.Status != "enabled" || a.Cookie == "" {
			continue
		}
		out = append(out, quotaFor(a, now))
	}
	writeJSON(w, 200, map[string]any{
		"now":      now.Unix(),
		"accounts": out,
		"note":     "Buckets as shown on the Gemini web usage page (gemini.google.com/usage); queried live on every call, not cached. Google publishes no absolute numbers, only that limits refresh every 5 h until a weekly cap.",
	})
}
