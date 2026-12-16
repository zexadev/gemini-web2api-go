package app

import (
	"errors"
	"testing"
)

// #138：号已经挑好、只是拿不到出口的失败请求，结果里要带上这个号。账号是 0 的记录在面板上
// 显示成「匿名」，没开匿名优先的人会以为请求走了匿名。
func TestSlotFailureKeepsPickedAccount(t *testing.T) {
	ids := withDeadProxies(t, false, 1)
	acct := addTestAccount(t, "attribSlot")
	bindAccountProxy(acct, ids[0])
	s := getSlot(ids[0])
	s.mu.Lock()
	s.inflight = 5 // 唯一的出口满了
	s.mu.Unlock()

	res, err := streamGenerateOnce("hi", "hi", Models["gemini-4-hydrogen"], nil, nil, nil, map[int64]bool{})
	var rle *RateLimitError
	if !errors.As(err, &rle) {
		t.Fatalf("出口满了应报 429，得到 %v", err)
	}
	if res.AccountID != acct || res.AccountLabel == "" {
		t.Fatalf("单轮：结果应带上挑中的号 %d，实际 %d（%q）", acct, res.AccountID, res.AccountLabel)
	}

	a := accountByID(acct)
	conv := &convState{cookie: a.Cookie, isLogin: true, accountID: acct, proxyID: ids[0]}
	res, err = streamGenerateConv("hi", Models["gemini-4-hydrogen"], conv, nil, nil)
	if !errors.As(err, &rle) || res.AccountID != acct {
		t.Fatalf("多轮：出口满了应报 429 且带上会话的号 %d，实际 %d（err=%v）", acct, res.AccountID, err)
	}
}

// 指定的号被停用时，失败结果也带上这个号。
func TestPinnedAccountUnavailableKeepsAccount(t *testing.T) {
	acct := addTestAccount(t, "attribPin")
	if _, err := getDB().Exec(`UPDATE accounts SET status='disabled' WHERE id=?`, acct); err != nil {
		t.Fatal(err)
	}
	mc := Models["gemini-4-hydrogen"]
	mc.PinAccountID = acct
	res, err := streamGenerateOnce("hi", "hi", mc, nil, nil, nil, map[int64]bool{})
	var pinned *pinnedAccountError
	if !errors.As(err, &pinned) {
		t.Fatalf("应报指定的号不可用，得到 %v", err)
	}
	if res.AccountID != acct || res.AccountLabel == "" {
		t.Fatalf("结果应带上指定的号 %d，实际 %d（%q）", acct, res.AccountID, res.AccountLabel)
	}
}
