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

// accountTier 返回账号档位，查不到返回 0。按 cookie+authuser 缓存，跟 XSRF 同一个 key。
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
	if err != nil || t <= 0 {
		logf("[tier] 查账号档位失败，按未知处理: %v", err)
		e = tierEntry{tier: 0, fetched: time.Now(), ttl: tierRetryTTL}
	}
	tierMu.Lock()
	tierCache[key] = e
	tierMu.Unlock()
	return e.tier
}

func fetchAccountTier(cookie, sapisid, xsrf, proxyURL string, authuser int) (int, error) {
	freq, _ := json.Marshal([]any{[]any{[]any{"jSf9Qc", "[]", nil, "generic"}}})
	form := url.Values{"f.req": {string(freq)}, "at": {xsrf}}
	ep := fmt.Sprintf("%s/_/BardChatUi/data/batchexecute?rpcids=jSf9Qc&source-path=%%2Fusage&bl=%s&hl=en&_reqid=%d&rt=c",
		geminiBase(authuser), currentBL(proxyURL), time.Now().UnixNano()%1000000)
	h := buildGeminiHeaders(cookie, sapisid, "")
	setAuthUserHeaders(h, authuser)
	delete(h, "x-goog-ext-525001261-jspb")
	st, _, body, err := uploadPost(ep, h, []byte(form.Encode()), proxyURL)
	if err != nil {
		return 0, err
	}
	if st != 200 {
		return 0, fmt.Errorf("jSf9Qc HTTP %d", st)
	}
	return parseTierPayload(string(body))
}

func parseTierPayload(body string) (int, error) {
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
