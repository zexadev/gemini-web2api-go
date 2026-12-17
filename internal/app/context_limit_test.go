package app

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

const (
	rejectedTooLargeRaw = ")]}'\n\n38\n[[\"wrb.fr\",null,null,null,null,[3]]]\n"
	transientRejectRaw  = ")]}'\n\n120\n[[\"wrb.fr\",null,null,null,null,[3,null,[[\"type.googleapis.com/assistant.boq.bard.application.BardErrorInfo\",[1155]]]]]]\n"
)

func TestUpstreamRejectedTooLarge(t *testing.T) {
	big := promptRejectBytes + 1
	for _, c := range []struct {
		name  string
		raw   string
		bytes int
		want  bool
	}{
		{"大正文 + 光秃秃的 [3]", rejectedTooLargeRaw, big, true},
		{"小正文 + [3]：没见过，照旧重试", rejectedTooLargeRaw, promptRejectBytes, false},
		{"[3] 后面带 BardErrorInfo", transientRejectRaw, big, false},
		{"正常响应", okRaw, big, false},
		{"空响应", rejectedRaw, big, false},
	} {
		if got := upstreamRejectedTooLarge(c.raw, c.bytes); got != c.want {
			t.Errorf("%s：got %v want %v", c.name, got, c.want)
		}
	}
}

// withLimitTestAccount 起一个走假出口的号：/app 给 token，jSf9Qc 回 tier，StreamGenerate 交给 gen。
func withLimitTestAccount(t *testing.T, tier int, configure func(*RuntimeConfig),
	gen func(r *http.Request) (*http.Response, error)) (int64, string) {
	t.Helper()
	cookie := fmt.Sprintf("SAPISID=limit-test-%s; OSID=test", strings.ReplaceAll(t.Name(), "/", "-"))
	withGenerationPage(t, false, func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Path == "/app":
			return generationPage(200, "", `{"SNlM0e":"tok:1234567890"}`)(r)
		case r.URL.Query().Get("rpcids") == "jSf9Qc" && tier == 0: // 查不到档位
			return generationPage(500, "", "")(r)
		case r.URL.Query().Get("rpcids") == "jSf9Qc" && tier == tierWorkspace:
			return generationPage(200, "", `[["wrb.fr","jSf9Qc",null,null,null,[7,null,[["type.googleapis.com/assistant.boq.bard.application.BardErrorInfo",[1007]]]],"generic"]]`)(r)
		case r.URL.Query().Get("rpcids") == "jSf9Qc":
			return generationPage(200, "", testFrame(t, fmt.Sprintf(`[%d,[],false]`, tier)))(r)
		case r.URL.Query().Get("rpcids") == "GzXR5e":
			return generationPage(200, "", "[]")(r)
		case strings.HasSuffix(r.URL.Path, "/StreamGenerate"):
			return gen(r)
		}
		return nil, fmt.Errorf("unexpected request: %s", r.URL)
	})
	rtMu.Lock()
	rtVal.RetryAttempts, rtVal.RetryDelaySec = 3, 0
	if configure != nil {
		configure(&rtVal)
	}
	rtMu.Unlock()
	id, err := accountAdd("limit-test", cookie, "")
	if err != nil {
		t.Fatal(err)
	}
	bindAccountProxy(id, 99901201)
	t.Cleanup(func() {
		_ = accountDelete(id)
		invalidateXSRF(cookie)
		tierMu.Lock()
		delete(tierCache, xsrfKey(cookie, 0))
		tierMu.Unlock()
	})
	return id, cookie
}

// 上游嫌大直接拒：一次就报超长，不再按空响应重试；小请求和带 BardErrorInfo 的照旧重试。
func TestUpstreamTooLargeNotRetried(t *testing.T) {
	big := strings.Repeat("word ", promptRejectBytes/5+100)
	for _, c := range []struct {
		name      string
		prompt    string
		raw       string
		wantCalls int
		tooLong   bool
	}{
		{"大正文被拒", big, rejectedTooLargeRaw, 1, true},
		{"小正文被拒", "hi", rejectedTooLargeRaw, 3, false},
		{"大正文瞬时拒绝", big, transientRejectRaw, 3, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			calls := 0
			id, cookie := withLimitTestAccount(t, 6, nil, func(r *http.Request) (*http.Response, error) {
				calls++
				return generationPage(200, "", c.raw)(r)
			})
			_, err := streamGenerateOnce(c.prompt, "", ModelConfig{Mode: 1, PinAccountID: id}, nil, nil, nil, nil)
			if calls != c.wantCalls {
				t.Errorf("单轮：发了 %d 次，应为 %d", calls, c.wantCalls)
			}
			var ptl *PromptTooLongError
			if got := errors.As(err, &ptl) && ptl.Kind == limitUpstreamRejected; got != c.tooLong {
				t.Errorf("单轮：报超长 %v，应为 %v（%v）", got, c.tooLong, err)
			}

			calls = 0
			conv := &convState{cookie: cookie, sapisid: extractSAPISID(cookie), isLogin: true,
				accountID: id, proxyID: 99901201}
			_, err = streamGenerateConv(c.prompt, ModelConfig{Mode: 1}, conv, nil, nil)
			if calls != c.wantCalls {
				t.Errorf("多轮：发了 %d 次，应为 %d", calls, c.wantCalls)
			}
			if got := errors.As(err, &ptl) && ptl.Kind == limitUpstreamRejected; got != c.tooLong {
				t.Errorf("多轮：报超长 %v，应为 %v（%v）", got, c.tooLong, err)
			}
		})
	}
}

func TestInlinePromptBudget(t *testing.T) {
	for setting, want := range map[int]int{0: promptInlineMaxBytes, 128000: 128000,
		promptInlineMaxBytes: promptInlineMaxBytes, 2000000: promptInlineMaxBytes} {
		if got := inlinePromptBudget(setting); got != want {
			t.Errorf("max_prompt_bytes=%d：got %d want %d", setting, got, want)
		}
	}
}

// stubContextUpload 把转附件的上传换成假的，返回上传过的文件名。
func stubContextUpload(t *testing.T) *[]string {
	t.Helper()
	var names []string
	old := uploadBytesFn
	t.Cleanup(func() { uploadBytesFn = old })
	uploadBytesFn = func(_ string, _ int, _ string, _ []byte, filename string, _ ...string) (string, error) {
		names = append(names, filename)
		return "/contrib_service/ttl_1d/test", nil
	}
	return &names
}

// 正文超过 70 万字节：max_prompt_bytes 填 0 或填得更大，付费号也照样转附件，不内联发出去。
func TestInlineCapAppliesWhateverTheSetting(t *testing.T) {
	big := strings.Repeat("word ", 150000) // 75 万字节
	for _, setting := range []int{0, 2000000} {
		t.Run(fmt.Sprint(setting), func(t *testing.T) {
			uploads := stubContextUpload(t)
			var sent []int
			id, _ := withLimitTestAccount(t, 6, func(c *RuntimeConfig) { c.MaxPromptBytes = setting },
				func(r *http.Request) (*http.Response, error) {
					if err := r.ParseForm(); err != nil {
						return nil, err
					}
					sent = append(sent, len(r.PostForm.Get("f.req")))
					return generationPage(200, "", okRaw)(r)
				})
			if _, err := streamGenerateOnce(big, "", ModelConfig{Mode: 1, PinAccountID: id}, nil, nil, nil, nil); err != nil {
				t.Fatal(err)
			}
			if len(*uploads) != 1 || (*uploads)[0] != contextFileName || len(sent) != 1 || sent[0] > 100000 {
				t.Fatalf("应转成附件再发：上传 %v，发出的 f.req 长度 %v", *uploads, sent)
			}
		})
	}
}

// 匿名转不了附件：token 没超（一长串破折号，75 万字节才一万多 token）但正文超过硬上限，直接报错，不发出去。
func TestInlineCapAnonymousRejected(t *testing.T) {
	initTokenizer()
	if !tokenizerOK {
		t.Skip("tokenizer 没加载上")
	}
	calls := 0
	withGenerationPage(t, false, func(r *http.Request) (*http.Response, error) {
		calls++
		return generationPage(200, "", okRaw)(r)
	})
	rtMu.Lock()
	rtVal.RetryAttempts, rtVal.MaxPromptBytes = 1, 0
	rtMu.Unlock()
	if hasCookie() {
		t.Skip("测试库里还有别的号")
	}
	_, err := streamGenerateOnce(strings.Repeat("-", 750000), "", ModelConfig{Mode: 1}, nil, nil, nil, nil)
	var ptl *PromptTooLongError
	if !errors.As(err, &ptl) || ptl.Kind != limitInlineMax || calls != 0 {
		t.Fatalf("匿名 75 万字节应直接报超长：err=%v 请求了 %d 次", err, calls)
	}
}

// 多轮不转附件：正文超过硬上限直接报错，不挑号、不发。
func TestInlineCapMultiTurn(t *testing.T) {
	resetConversationTestState(t)
	calls := 0
	stubConversationTestTurn(t, func(string, ModelConfig, *convState) (*StreamResult, error) {
		calls++
		return &StreamResult{}, errors.New("不该发出去")
	})
	msgs := []map[string]interface{}{{"role": "user", "content": strings.Repeat("word ", 150000)}}
	_, _, _, err := callGeminiConv(msgs, Models["gemini-3.5-flash-lite"], nil, nil, nil, nil)
	var ptl *PromptTooLongError
	if !errors.As(err, &ptl) || ptl.Kind != limitInlineMax || calls != 0 {
		t.Fatalf("多轮 75 万字节应直接报超长：err=%v 发了 %d 次", err, calls)
	}
}

func TestRoutePrompt(t *testing.T) {
	initTokenizer()
	if !tokenizerOK {
		t.Skip("tokenizer 没加载上")
	}
	mid := strings.Repeat("word ", 60000)   // 30 万字节、6 万 token
	over := strings.Repeat("word ", 120000) // 60 万字节、12 万 token
	huge := strings.Repeat("word ", 920000) // 460 万字节、92 万 token
	dashes := strings.Repeat("-", 750000)   // 75 万字节、一万多 token
	const inline, attach = "内联", "转附件"
	type acct struct {
		name     string
		signedIn bool
		tier     int
	}
	anon, free, unknown := acct{"匿名", false, 0}, acct{"免费号", true, 1}, acct{"查不到档位", true, 0}
	paid, workspace := acct{"付费号", true, 6}, acct{"Workspace", true, tierWorkspace}
	for _, c := range []struct {
		a       acct
		prompt  string
		setting int
		want    any // inline / attach / promptLimit
	}{
		// 免费号 / 匿名不看 max_prompt_bytes：没超 token 上限就内联，不转附件
		{anon, mid, 128000, inline},
		{free, mid, 128000, inline},
		{unknown, mid, 128000, inline},
		{anon, over, 128000, limitFreeContext},
		{free, over, 128000, limitFreeContext},
		{unknown, over, 0, limitFreeContext},
		{free, dashes, 0, limitInlineMax},
		// 付费号：超过 max_prompt_bytes 转附件，0 按 70 万算
		{paid, mid, 128000, attach},
		{paid, mid, 0, inline},
		{paid, over, 128000, attach},
		{paid, dashes, 0, attach},
		{paid, huge, 128000, limitPaidContext},
		{workspace, mid, 128000, attach},
		{workspace, huge, 128000, limitPaidContext},
	} {
		gotAttach, err := routePrompt(c.prompt, c.setting, c.a.signedIn, c.a.tier)
		var got any = inline
		var ptl *PromptTooLongError
		switch {
		case errors.As(err, &ptl):
			got = ptl.Kind
		case err != nil:
			got = err
		case gotAttach:
			got = attach
		}
		if got != c.want {
			t.Errorf("%s，%d 字节，max_prompt_bytes=%d：got %v want %v", c.a.name, len(c.prompt), c.setting, got, c.want)
		}
	}
}

// 免费号：正文超过 max_prompt_bytes 也照样内联发出去，不上传附件（附件跟正文共用额度，转了只会让
// 最新内容落到最先被截的尾部）；超过 token 上限在发任何东西之前就报错。
func TestFreeAccountInlinesInsteadOfAttaching(t *testing.T) {
	initTokenizer()
	if !tokenizerOK {
		t.Skip("tokenizer 没加载上")
	}
	for _, c := range []struct {
		name     string
		tier     int
		prompt   string
		wantSent int // 发出去的 f.req 至少多长，0 = 不该发
		wantUp   int
	}{
		{"免费号 30 万字节", 1, strings.Repeat("word ", 60000), 300000, 0},
		{"免费号 60 万字节", 1, strings.Repeat("word ", 120000), 0, 0},
		{"查不到档位 60 万字节", 0, strings.Repeat("word ", 120000), 0, 0},
		{"付费号 30 万字节", 6, strings.Repeat("word ", 60000), 1, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			uploads := stubContextUpload(t)
			var sent []int
			id, _ := withLimitTestAccount(t, c.tier, func(rc *RuntimeConfig) { rc.MaxPromptBytes = 128000 },
				func(r *http.Request) (*http.Response, error) {
					if err := r.ParseForm(); err != nil {
						return nil, err
					}
					sent = append(sent, len(r.PostForm.Get("f.req")))
					return generationPage(200, "", okRaw)(r)
				})
			_, err := streamGenerateOnce(c.prompt, "", ModelConfig{Mode: 1, PinAccountID: id}, nil, nil, nil, nil)
			if len(*uploads) != c.wantUp {
				t.Errorf("上传了 %v，应为 %d 个", *uploads, c.wantUp)
			}
			if c.wantSent == 0 {
				var ptl *PromptTooLongError
				if !errors.As(err, &ptl) || ptl.Kind != limitFreeContext || len(sent) != 0 {
					t.Fatalf("应在发出前报超长：err=%v 发了 %v", err, sent)
				}
				return
			}
			if err != nil || len(sent) != 1 || sent[0] < c.wantSent {
				t.Fatalf("err=%v 发出的 f.req 长度 %v，应至少 %d", err, sent, c.wantSent)
			}
			if c.wantUp > 0 && sent[0] > 100000 {
				t.Fatalf("转了附件，发出去的正文不该还有 %d", sent[0])
			}
		})
	}
}

// 多轮不转附件：免费号超过 token 上限不发；付费号正文超过 max_prompt_bytes 照样内联发。
func TestMultiTurnContextByTier(t *testing.T) {
	initTokenizer()
	if !tokenizerOK {
		t.Skip("tokenizer 没加载上")
	}
	for _, c := range []struct {
		name   string
		tier   int
		prompt string
		send   bool
	}{
		{"免费号 60 万字节", 1, strings.Repeat("word ", 120000), false},
		{"付费号 60 万字节", 6, strings.Repeat("word ", 120000), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var sent []int
			id, cookie := withLimitTestAccount(t, c.tier, func(rc *RuntimeConfig) { rc.MaxPromptBytes = 128000 },
				func(r *http.Request) (*http.Response, error) {
					if err := r.ParseForm(); err != nil {
						return nil, err
					}
					sent = append(sent, len(r.PostForm.Get("f.req")))
					return generationPage(200, "", okRaw)(r)
				})
			conv := &convState{cookie: cookie, sapisid: extractSAPISID(cookie), isLogin: true,
				accountID: id, proxyID: 99901201}
			_, err := streamGenerateConv(c.prompt, ModelConfig{Mode: 1}, conv, nil, nil)
			if c.send {
				if err != nil || len(sent) != 1 || sent[0] < len(c.prompt) {
					t.Fatalf("付费号应内联发出：err=%v 发出 %v", err, sent)
				}
				return
			}
			var ptl *PromptTooLongError
			if !errors.As(err, &ptl) || ptl.Kind != limitFreeContext || len(sent) != 0 {
				t.Fatalf("免费号应在发出前报超长：err=%v 发出 %v", err, sent)
			}
		})
	}
}

// withTieredAccounts 往池里放几个号（按 tiers 给档位），都走同一个假出口；gen 收到的请求带着
// 发请求那个号的 cookie。返回号的 id，顺序跟 tiers 一样（先加的先被挑）。
func withTieredAccounts(t *testing.T, tiers []int, configure func(*RuntimeConfig),
	gen func(r *http.Request) (*http.Response, error)) []int64 {
	t.Helper()
	if hasCookie() {
		t.Skip("测试库里还有别的号")
	}
	tierOf := map[string]int{}
	var ids []int64
	for i, tier := range tiers {
		cookie := fmt.Sprintf("SAPISID=tiered-%d-%s; OSID=test", i, strings.ReplaceAll(t.Name(), "/", "-"))
		tierOf[cookie] = tier
		id, err := accountAdd(fmt.Sprintf("tiered-%d", i), cookie, "")
		if err != nil {
			t.Fatal(err)
		}
		bindAccountProxy(id, 99901201)
		ids = append(ids, id)
		t.Cleanup(func() {
			_ = accountDelete(id)
			invalidateXSRF(cookie)
			tierMu.Lock()
			delete(tierCache, xsrfKey(cookie, 0))
			tierMu.Unlock()
			seenTier.Delete(id)
		})
	}
	withGenerationPage(t, false, func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Path == "/app":
			return generationPage(200, "", `{"SNlM0e":"tok:1234567890"}`)(r)
		case r.URL.Query().Get("rpcids") == "jSf9Qc":
			return generationPage(200, "", testFrame(t, fmt.Sprintf(`[%d,[],false]`, tierOf[r.Header.Get("Cookie")])))(r)
		case r.URL.Query().Get("rpcids") == "GzXR5e":
			return generationPage(200, "", "[]")(r)
		case strings.HasSuffix(r.URL.Path, "/StreamGenerate"):
			return gen(r)
		}
		return nil, fmt.Errorf("unexpected request: %s", r.URL)
	})
	rtMu.Lock()
	rtVal.RetryAttempts, rtVal.RetryDelaySec, rtVal.MaxPromptBytes = 1, 0, 128000
	if configure != nil {
		configure(&rtVal)
	}
	rtMu.Unlock()
	return ids
}

func accountCookie(id int64) string {
	if a := accountByID(id); a != nil {
		return a.Cookie
	}
	return ""
}

// 免费号和付费号混着的池子：长对话挑到免费号就换号，最后由付费号转附件发出去；下一次直接跳过
// 已知是免费号的。全是免费号时报免费号的超长，不能报成别的错。
func TestLongPromptMovesToPaidAccount(t *testing.T) {
	initTokenizer()
	if !tokenizerOK {
		t.Skip("tokenizer 没加载上")
	}
	long := strings.Repeat("word ", 120000) // 12 万 token
	uploads := stubContextUpload(t)
	var sentBy []string
	ids := withTieredAccounts(t, []int{1, 6}, nil, func(r *http.Request) (*http.Response, error) {
		sentBy = append(sentBy, r.Header.Get("Cookie"))
		return generationPage(200, "", okRaw)(r)
	})
	free, paid := ids[0], ids[1]
	res, err := streamGenerateWithFiles(long, "", ModelConfig{Mode: 1}, nil, nil, nil)
	if err != nil || res.AccountID != paid || len(sentBy) != 1 || sentBy[0] != accountCookie(paid) || len(*uploads) != 1 {
		t.Fatalf("应换到付费号转附件发出：err=%v 号=%v 发出 %d 次 上传 %v", err, res.AccountID, len(sentBy), *uploads)
	}
	// 第二次：免费号已知是免费号，连挑都不挑（挑号会把 last_used_at 记成现在）
	if _, err := getDB().Exec(`UPDATE accounts SET last_used_at=0 WHERE id=?`, free); err != nil {
		t.Fatal(err)
	}
	if _, err := streamGenerateWithFiles(long, "", ModelConfig{Mode: 1}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if a := accountByID(free); a == nil || a.LastUsedAt != 0 {
		t.Fatal("已知是免费号还去挑它")
	}
	// 短对话照常轮到免费号
	if _, err := streamGenerateWithFiles("hi", "", ModelConfig{Mode: 1}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if a := accountByID(free); a == nil || a.LastUsedAt == 0 {
		t.Fatal("短对话也跳过了免费号")
	}
}

func TestLongPromptAllFreeAccounts(t *testing.T) {
	initTokenizer()
	if !tokenizerOK {
		t.Skip("tokenizer 没加载上")
	}
	sent := 0
	withTieredAccounts(t, []int{1, 1}, nil, func(r *http.Request) (*http.Response, error) {
		sent++
		return generationPage(200, "", okRaw)(r)
	})
	for i := 0; i < 2; i++ { // 第二次两个号都已知是免费号
		_, err := streamGenerateWithFiles(strings.Repeat("word ", 120000), "", ModelConfig{Mode: 1}, nil, nil, nil)
		var ptl *PromptTooLongError
		if !errors.As(err, &ptl) || ptl.Kind != limitFreeContext || !ptl.HasCookie || sent != 0 {
			t.Fatalf("第 %d 次：全是免费号应报免费号的超长：err=%v 发出 %d 次", i+1, err, sent)
		}
	}
}

// 匿名优先：短对话照样走匿名，长到匿名读不下的挑号（付费号转附件）。
func TestAnonFirstLongPromptUsesAccount(t *testing.T) {
	initTokenizer()
	if !tokenizerOK {
		t.Skip("tokenizer 没加载上")
	}
	stubContextUpload(t)
	var sentBy []string
	ids := withTieredAccounts(t, []int{6}, func(c *RuntimeConfig) { c.AnonFirst = true },
		func(r *http.Request) (*http.Response, error) {
			sentBy = append(sentBy, r.Header.Get("Cookie"))
			return generationPage(200, "", okRaw)(r)
		})
	mc := Models["gemini-3.6-flash"]
	if _, err := streamGenerateWithFiles("hi", "", mc, nil, nil, nil); err != nil || len(sentBy) != 1 || sentBy[0] != "" {
		t.Fatalf("短对话应走匿名：err=%v 发出 %q", err, sentBy)
	}
	res, err := streamGenerateWithFiles(strings.Repeat("word ", 120000), "", mc, nil, nil, nil)
	if err != nil || res.AccountID != ids[0] || len(sentBy) != 2 || sentBy[1] != accountCookie(ids[0]) {
		t.Fatalf("长对话应挑付费号：err=%v 发出 %d 次", err, len(sentBy))
	}
}

// 多轮新会话同样换号；全是免费号时报超长，不报成「没号可挑」。
func TestMultiTurnLongPromptMovesToPaidAccount(t *testing.T) {
	initTokenizer()
	if !tokenizerOK {
		t.Skip("tokenizer 没加载上")
	}
	for _, c := range []struct {
		tiers []int
		ok    bool
	}{{[]int{1, 6}, true}, {[]int{1, 1}, false}} {
		t.Run(fmt.Sprint(c.tiers), func(t *testing.T) {
			resetConversationTestState(t)
			var sent int
			ids := withTieredAccounts(t, c.tiers, nil, func(r *http.Request) (*http.Response, error) {
				sent++
				return generationPage(200, "", okRaw)(r)
			})
			msgs := []map[string]interface{}{{"role": "user", "content": strings.Repeat("word ", 120000)}}
			_, _, res, err := callGeminiConv(msgs, Models["gemini-3.5-flash-lite"], nil, nil, nil, nil)
			if c.ok {
				if err != nil || res.AccountID != ids[1] || sent != 1 {
					t.Fatalf("应换到付费号发出：err=%v 发出 %d 次", err, sent)
				}
				return
			}
			var ptl *PromptTooLongError
			if !errors.As(err, &ptl) || ptl.Kind != limitFreeContext || sent != 0 {
				t.Fatalf("全是免费号应报超长：err=%v 发出 %d 次", err, sent)
			}
		})
	}
}
