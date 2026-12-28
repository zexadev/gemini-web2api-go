package app

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sync"
	"time"
)

// 账号档位：rpc jSf9Qc（网页 /usage 页用的用量接口）返回的第一个数。实测免费号 1、Ultra 6，
// 其余付费档的值没见过，所以按「大于 1 = 付费」判。
//
//	f.req=[[["jSf9Qc","[]",null,"generic"]]]&at=<xsrf>
//	→ [档位, [[剩余, 已用比例, 窗口, [[重置秒, 纳秒]], …], …], false]
//
// 用途：付费号缺 botguard 时部分 mode 会挂起，要补 inner[49]=40；免费号不需要，补了反而让
// 临时对话失效（见 applyNoHangSlots）。

// tierWorkspace 是 Google Workspace 号的档位标记（#146）：jSf9Qc 对它回 BardErrorInfo 1007
// 「You don't have permission for this action」（个人版 /usage 页对 Workspace 号不开放），
// 拿不到数字档位。它不是「查失败」：结果稳定，按正常档位缓存；也不算付费号（paidAccount 为假）。
const tierWorkspace = -1

const (
	tierTTL      = 12 * time.Hour   // 档位基本不变
	tierRetryTTL = 10 * time.Minute // 查失败时多久后再查，期间按「不知道」处理
)

type tierEntry struct {
	tier    int // 0 = 不知道
	fetched time.Time
	ttl     time.Duration
}

var (
	tierMu    sync.Mutex
	tierCache = map[string]tierEntry{}
	// fetchTierFn 便于测试替换。
	fetchTierFn = fetchAccountTier
)

// accountTier 返回账号档位，查不到返回 0，Workspace 号返回 tierWorkspace。按 cookie+authuser 缓存，跟 XSRF 同一个 key。
func accountTier(cookie, sapisid, xsrf, proxyURL string, authuser int) int {
	if cookie == "" || xsrf == "" {
		return 0
	}
	key := xsrfKey(cookie, authuser)
	tierMu.Lock()
	if e, ok := tierCache[key]; ok && time.Since(e.fetched) < e.ttl {
		tierMu.Unlock()
		return e.tier
	}
	tierMu.Unlock()

	t, err := fetchTierFn(cookie, sapisid, xsrf, proxyURL, authuser)
	e := tierEntry{tier: t, fetched: time.Now(), ttl: tierTTL}
	if err != nil || (t <= 0 && t != tierWorkspace) {
		logf("[tier] 查账号档位失败，按未知处理: %v", err)
		e = tierEntry{tier: 0, fetched: time.Now(), ttl: tierRetryTTL}
	}
	tierMu.Lock()
	tierCache[key] = e
	tierMu.Unlock()
	return e.tier
}

func fetchAccountTier(cookie, sapisid, xsrf, proxyURL string, authuser int) (int, error) {
	body, err := fetchUsage(cookie, sapisid, xsrf, proxyURL, authuser)
	if err != nil {
		return 0, err
	}
	return parseTierPayload(body)
}

// fetchUsage 发一次 jSf9Qc，返回原始响应体。
func fetchUsage(cookie, sapisid, xsrf, proxyURL string, authuser int) (string, error) {
	freq, _ := json.Marshal([]any{[]any{[]any{"jSf9Qc", "[]", nil, "generic"}}})
	form := url.Values{"f.req": {string(freq)}, "at": {xsrf}}
	ep := fmt.Sprintf("%s/_/BardChatUi/data/batchexecute?rpcids=jSf9Qc&source-path=%%2Fusage&bl=%s&hl=en&_reqid=%d&rt=c",
		geminiBase(authuser), currentBL(proxyURL), time.Now().UnixNano()%1000000)
	h := buildGeminiHeaders(cookie, sapisid, "")
	setAuthUserHeaders(h, authuser)
	delete(h, "x-goog-ext-525001261-jspb")
	st, _, body, err := uploadPost(ep, h, []byte(form.Encode()), proxyURL)
	if err != nil {
		return "", err
	}
	if st != 200 {
		return "", fmt.Errorf("jSf9Qc HTTP %d", st)
	}
	return string(body), nil
}

// accountQuotaReset 现查一次账号用量：有额度桶用完时返回其中最晚的重置时间，ok=false 表示
// 没有桶用完或者查不到。不走档位缓存——要的是降级这一刻的剩余量。
func accountQuotaReset(accountID int64) (time.Time, bool) {
	a := accountByID(accountID)
	if a == nil || a.Cookie == "" {
		return time.Time{}, false
	}
	proxyURL, _, err := resolveSecondaryProxy(a.ProxyID)
	if err != nil {
		logf("[strict_model] 账号 #%d 查用量无可用代理: %v", accountID, err)
		return time.Time{}, false
	}
	xsrf, err := getXSRF(a.Cookie, a.AuthUser, proxyURL)
	if err != nil || xsrf == "" {
		logf("[strict_model] 账号 #%d 查用量拿不到 XSRF: %v", accountID, err)
		return time.Time{}, false
	}
	body, err := fetchUsage(a.Cookie, extractSAPISID(a.Cookie), xsrf, proxyURL, a.AuthUser)
	if err != nil {
		logf("[strict_model] 账号 #%d 查用量失败: %v", accountID, err)
		return time.Time{}, false
	}
	return exhaustedQuotaReset(body)
}

// exhaustedQuotaReset 从 jSf9Qc 响应里找用完的额度桶（5 小时 / 每周），返回最晚的重置时间。
// 桶形如 [剩余, 已用比例, 窗口, [[重置秒, 纳秒]], null, null, 满额]。
//
// 「用完」按剩余 <= 0 或已用比例 >= 0.99 判：剩余量是从满额往下减的（2026-10-20 实测），
// 但还没实际观察过用完那一刻的值，JSPB 对 0 可能省成 null，所以 null 也算 0；每条消息按
// 模型扣几十个单位，剩一点点时也会降级，所以比例留了 1% 的余量。
func exhaustedQuotaReset(body string) (time.Time, bool) {
	var latest time.Time
	for _, p := range wrbPayloads(body) {
		if len(p) < 2 {
			continue
		}
		buckets, _ := p[1].([]any)
		for _, it := range buckets {
			b, _ := it.([]any)
			if len(b) < 4 {
				continue
			}
			remaining, _ := b[0].(float64)
			used, _ := b[1].(float64)
			if remaining > 0 && used < 0.99 {
				continue
			}
			ts, _ := b[3].([]any)
			if len(ts) == 0 {
				continue
			}
			pair, _ := ts[0].([]any)
			if len(pair) == 0 {
				continue
			}
			sec, _ := pair[0].(float64)
			if sec <= 0 {
				continue
			}
			if t := time.Unix(int64(sec), 0); t.After(latest) {
				latest = t
			}
		}
	}
	return latest, !latest.IsZero()
}

func parseTierPayload(body string) (int, error) {
	if hasBardError(body, 1007) {
		return tierWorkspace, nil
	}
	for _, p := range wrbPayloads(body) {
		if len(p) == 0 {
			continue
		}
		if f, ok := p[0].(float64); ok && f > 0 {
			return int(f), nil
		}
	}
	return 0, fmt.Errorf("jSf9Qc: no tier in response")
}

// paidAccount 是 accountTier 的布尔版：确定是付费号才为真，查不到按免费处理（维持旧行为）。
func paidAccount(cookie, sapisid, xsrf, proxyURL string, authuser int) bool {
	return accountTier(cookie, sapisid, xsrf, proxyURL, authuser) > 1
}

// accountIsPaid 按池里账号查档位。proxyID 是这个号刚才实际走的出口：XSRF 和档位缓存里
// 多半已经有了，查不到时现取也从同一个出口出去。
func accountIsPaid(accountID, proxyID int64) bool {
	a := accountByID(accountID)
	if a == nil || a.Cookie == "" {
		return false
	}
	proxyURL, _, err := resolveSecondaryProxy(proxyID)
	if err != nil {
		return false
	}
	xsrf, err := getXSRF(a.Cookie, a.AuthUser, proxyURL)
	if err != nil {
		return false
	}
	return paidAccount(a.Cookie, extractSAPISID(a.Cookie), xsrf, proxyURL, a.AuthUser)
}
