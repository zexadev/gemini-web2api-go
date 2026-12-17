package app

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

// takeRetired 让测试直接从待删队列里收：不起后台 worker，收到什么就是 convRetire 交出去的什么。
func takeRetired(t *testing.T, autoDelete bool) func() []retiredConv {
	t.Helper()
	resetConversationTestState(t)
	rtMu.Lock()
	rtVal.AutoDeleteConversation = autoDelete
	rtMu.Unlock()
	convRetireOnce.Do(func() {}) // 测试里不起 worker
	drain := func() []retiredConv {
		var got []retiredConv
		for {
			select {
			case r := <-convRetireCh:
				got = append(got, r)
			default:
				return got
			}
		}
	}
	drain()
	t.Cleanup(func() { drain() })
	return drain
}

func loginConv(cid string, age time.Duration) *convState {
	return &convState{cid: cid, isLogin: true, accountID: 7, updated: time.Now().Add(-age)}
}

func retiredCIDs(rs []retiredConv) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.st.cid)
	}
	return out
}

// 过期的会话每分钟清掉；开着自动删会话时，登录号的交给后台删，匿名的不删，没过期的留着。
func TestConvSweepRetiresExpiredLoginConversations(t *testing.T) {
	for _, autoDelete := range []bool{true, false} {
		t.Run(map[bool]string{true: "开自动删", false: "关自动删"}[autoDelete], func(t *testing.T) {
			drain := takeRetired(t, autoDelete)
			convMu.Lock()
			convStore["old-login"] = loginConv("c_old", convTTL+time.Second)
			convStore["old-anon"] = &convState{cid: "c_anon", updated: time.Now().Add(-convTTL - time.Second)}
			convStore["fresh"] = loginConv("c_fresh", time.Minute)
			convMu.Unlock()

			convSweep()

			convMu.Lock()
			_, oldLeft := convStore["old-login"]
			_, anonLeft := convStore["old-anon"]
			_, freshLeft := convStore["fresh"]
			convMu.Unlock()
			if oldLeft || anonLeft || !freshLeft {
				t.Fatalf("过期的要清掉、没过期的留着，old=%v anon=%v fresh=%v", oldLeft, anonLeft, freshLeft)
			}
			got := retiredCIDs(drain())
			want := []string{"c_old"}
			if !autoDelete {
				want = nil
			}
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("交去删的应是 %v，实际 %v", want, got)
			}
		})
	}
}

// convTake 碰到过期的会话：不续接，也交去删。
func TestConvTakeRetiresExpired(t *testing.T) {
	drain := takeRetired(t, true)
	convMu.Lock()
	convStore["head"] = loginConv("c_expired", convTTL+time.Second)
	convMu.Unlock()
	if got, _ := convTake([]string{"head", "suffix"}); got != nil {
		t.Fatal("过期的会话不能续接")
	}
	if got := retiredCIDs(drain()); len(got) != 1 || got[0] != "c_expired" {
		t.Fatalf("过期的会话要交去删，实际 %v", got)
	}
}

// 同一个键存进另一路会话：旧的那路被顶掉，交去删；同一路会话重存不算。
func TestConvPutRetiresReplacedConversation(t *testing.T) {
	drain := takeRetired(t, true)
	convPut("k", loginConv("c_first", 0))
	convPut("k", loginConv("c_first", 0))
	if got := drain(); len(got) != 0 {
		t.Fatalf("同一路会话重存不该删，实际 %v", retiredCIDs(got))
	}
	convPut("k", loginConv("c_second", 0))
	if got := retiredCIDs(drain()); len(got) != 1 || got[0] != "c_first" {
		t.Fatalf("被顶掉的那路要交去删，实际 %v", got)
	}
}

// 会话数超上限时淘汰最旧的，也交去删。
func TestConvPutRetiresEvictedOldest(t *testing.T) {
	drain := takeRetired(t, true)
	convMu.Lock()
	for i := 0; i < convMax; i++ {
		convStore[string(rune('a'+i%26))+strings.Repeat("x", i/26)] = loginConv("c_mid", time.Minute)
	}
	convStore["oldest"] = loginConv("c_oldest", time.Hour)
	convMu.Unlock()
	convPut("new", loginConv("c_new", 0))
	if got := retiredCIDs(drain()); len(got) != 1 || got[0] != "c_oldest" {
		t.Fatalf("应淘汰最旧的那路，实际 %v", got)
	}
}

// 续接失败：旧的会话头已经取走、不放回，客户端重试会另起新会话，这一路交去删。
// 首轮就失败的没有 cid，不删；续接成功的不删。
func TestCallGeminiConvRetiresFailedContinuation(t *testing.T) {
	drain := takeRetired(t, true)
	mc := Models["gemini-3.5-flash-lite"]
	first := []map[string]interface{}{{"role": "user", "content": "first-question"}}
	next := append(append([]map[string]interface{}{}, first...),
		map[string]interface{}{"role": "assistant", "content": "first-answer"},
		map[string]interface{}{"role": "user", "content": "follow-up"})
	fail := true
	stubConversationTestTurn(t, func(_ string, _ ModelConfig, st *convState) (*StreamResult, error) {
		if st.turn == 0 && fail {
			return &StreamResult{}, errors.New("首轮失败")
		}
		if st.turn > 0 && fail {
			return &StreamResult{}, errors.New("续接失败")
		}
		st.cid, st.isLogin, st.accountID = "c_conv", true, 7
		st.turn++
		return &StreamResult{Raw: conversationTestRaw(t, "first-answer")}, nil
	})

	if _, _, _, err := callGeminiConv(first, mc, nil, nil, nil, nil); err == nil {
		t.Fatal("首轮应失败")
	}
	if got := drain(); len(got) != 0 {
		t.Fatalf("首轮失败没有 cid，不该删，实际 %v", retiredCIDs(got))
	}

	fail = false
	if _, _, _, err := callGeminiConv(first, mc, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := callGeminiConv(next, mc, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := drain(); len(got) != 0 {
		t.Fatalf("续接成功不该删，实际 %v", retiredCIDs(got))
	}

	fail = true
	again := append(append([]map[string]interface{}{}, next...),
		map[string]interface{}{"role": "assistant", "content": "first-answer"},
		map[string]interface{}{"role": "user", "content": "third"})
	if _, _, _, err := callGeminiConv(again, mc, nil, nil, nil, nil); err == nil {
		t.Fatal("续接应失败")
	}
	got := drain()
	if len(got) != 1 || got[0].st.cid != "c_conv" || got[0].why != "续接失败" {
		t.Fatalf("续接失败的那路要交去删，实际 %+v", got)
	}
}

// 续接上游回了但解析不出内容：这一路同样不放回，交去删。
func TestCallGeminiConvRetiresEmptyContinuation(t *testing.T) {
	drain := takeRetired(t, true)
	mc := Models["gemini-3.5-flash-lite"]
	first := []map[string]interface{}{{"role": "user", "content": "original-question"}}
	stubConversationTestTurn(t, func(_ string, _ ModelConfig, st *convState) (*StreamResult, error) {
		text := "answer"
		if st.turn > 0 {
			text = ""
		}
		st.cid, st.isLogin, st.accountID = "c_empty", true, 7
		st.turn++
		return &StreamResult{Raw: conversationTestRaw(t, text)}, nil
	})
	if _, _, _, err := callGeminiConv(first, mc, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	next := append(append([]map[string]interface{}{}, first...),
		map[string]interface{}{"role": "assistant", "content": "answer"},
		map[string]interface{}{"role": "user", "content": "next"})
	if _, _, _, err := callGeminiConv(next, mc, nil, nil, nil, nil); err == nil {
		t.Fatal("没有内容应报错")
	}
	got := drain()
	if len(got) != 1 || got[0].st.cid != "c_empty" || got[0].why != "回复没有内容" {
		t.Fatalf("没有内容的那路要交去删，实际 %+v", got)
	}
}

// 后台真去删：用账号现在的 cookie 发 GzXR5e，参数是那路会话的 cid；号停用了就不删。
func TestDeleteRetiredConvUsesCurrentAccountCookie(t *testing.T) {
	deleted := make(chan string, 4)
	withGenerationPage(t, false, func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Path == "/app":
			return generationPage(200, "", `{"SNlM0e":"tok:1234567890"}`)(r)
		case r.URL.Query().Get("rpcids") == "GzXR5e":
			if err := r.ParseForm(); err != nil {
				t.Error(err)
			}
			deleted <- r.Header.Get("Cookie") + " | " + r.PostForm.Get("f.req")
			return generationPage(200, "", "[]")(r)
		}
		return nil, errors.New("unexpected request: " + r.URL.String())
	})
	const cookie = "SAPISID=retire-test; OSID=test"
	id, err := accountAdd("retire-test", cookie, "")
	if err != nil {
		t.Fatal(err)
	}
	bindAccountProxy(id, 99901201)
	t.Cleanup(func() {
		_ = accountDelete(id)
		invalidateXSRF(cookie)
	})

	st := convState{cid: "c_retired42", isLogin: true, accountID: id, cookie: "SAPISID=stale-cookie"}
	deleteRetiredConv(st, "测试")
	select {
	case got := <-deleted:
		if !strings.HasPrefix(got, cookie+" | ") || !strings.Contains(got, `c_retired42`) {
			t.Fatalf("要用账号现在的 cookie 删这路会话，实际 %s", got)
		}
	default:
		t.Fatal("没有发删除请求")
	}

	if err := accountSetStatus(id, "disabled"); err != nil {
		t.Fatal(err)
	}
	deleteRetiredConv(st, "测试")
	select {
	case got := <-deleted:
		t.Fatalf("号停用了不该删，实际发了 %s", got)
	default:
	}
}
