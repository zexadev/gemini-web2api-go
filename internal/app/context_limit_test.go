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

// 匿名转不了附件，正文超过硬上限直接报错，不发出去。
func TestInlineCapAnonymousRejected(t *testing.T) {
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
	_, err := streamGenerateOnce(strings.Repeat("word ", 150000), "", ModelConfig{Mode: 1}, nil, nil, nil, nil)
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
