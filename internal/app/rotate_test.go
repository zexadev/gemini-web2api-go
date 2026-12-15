package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// 哨兵必须是这串 JSPB，不能走 json.Marshal：后者会把 000 收成 0，服务端不认。
func TestRotate1PSIDTSBodyIsJSPBSentinel(t *testing.T) {
	const want = `[000,"-0000000000000000000"]`
	if rotate1PSIDTSBody != want {
		t.Fatalf("payload = %q，期望 %q", rotate1PSIDTSBody, want)
	}
	b, err := json.Marshal([]interface{}{0, "-0000000000000000000"})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) == rotate1PSIDTSBody {
		t.Fatal("json.Marshal 的结果碰巧跟哨兵一样了，这个测试该改")
	}
}

func TestCookieSubsetKeepsOnlyNamed(t *testing.T) {
	in := "SID=a; __Secure-1PSID=psid; SAPISID=sap; __Secure-1PSIDTS=ts; NID=n"
	got := cookieSubset(in, []string{"__Secure-1PSID", "__Secure-1PSIDTS"})
	if got != "__Secure-1PSID=psid; __Secure-1PSIDTS=ts" {
		t.Fatalf("got %q", got)
	}
}

func TestCookieSubsetSkipsEmptyAndDup(t *testing.T) {
	in := "__Secure-1PSID=psid; __Secure-1PSIDTS=; __Secure-1PSID=other"
	got := cookieSubset(in, rotate1PSIDTSCookies)
	if got != "__Secure-1PSID=psid" {
		t.Fatalf("got %q", got)
	}
}

func TestCookieValue(t *testing.T) {
	in := "SID=a; __Secure-1PSID=psid==; SAPISID=sap"
	if got := cookieValue(in, "__Secure-1PSID"); got != "psid==" {
		t.Fatalf("got %q", got)
	}
	if got := cookieValue(in, "nope"); got != "" {
		t.Fatalf("missing should be empty, got %q", got)
	}
}

func TestMergeSetCookieRefreshes1PSIDTS(t *testing.T) {
	base := "SID=a; __Secure-1PSID=psid; __Secure-1PSIDTS=oldts; SAPISID=sap"
	got := mergeSetCookie(base, []string{
		"__Secure-1PSIDTS=newts; Domain=.google.com; Secure; HttpOnly",
		"__Secure-3PSIDTS=new3; Domain=.google.com; Secure; HttpOnly",
	})
	if !strings.Contains(got, "__Secure-1PSIDTS=newts") {
		t.Errorf("1PSIDTS 没刷新: %s", got)
	}
	if strings.Contains(got, "oldts") {
		t.Errorf("旧 1PSIDTS 还在: %s", got)
	}
	if !strings.Contains(got, "__Secure-3PSIDTS=new3") {
		t.Errorf("3PSIDTS 没追加: %s", got)
	}
	for _, want := range []string{"SID=a", "__Secure-1PSID=psid", "SAPISID=sap"} {
		if !strings.Contains(got, want) {
			t.Errorf("丢了 %q: %s", want, got)
		}
	}
}

func TestAllow1PSIDTSRotateThrottle(t *testing.T) {
	const id int64 = -42
	defer func() {
		psidtsMu.Lock()
		delete(psidtsLastAt, id)
		psidtsMu.Unlock()
	}()
	if ok, _ := allow1PSIDTSRotate(id); !ok {
		t.Fatal("第一次应该放行")
	}
	note1PSIDTSAttempt(id, nil)
	ok, wait := allow1PSIDTSRotate(id)
	if ok {
		t.Fatal("60s 内应拦截")
	}
	if wait <= 0 || wait > min1PSIDTSInterval {
		t.Fatalf("wait=%s", wait)
	}
}

func TestNote1PSIDTSAttemptSkipsNetworkError(t *testing.T) {
	const id int64 = -43
	defer func() {
		psidtsMu.Lock()
		delete(psidtsLastAt, id)
		psidtsMu.Unlock()
	}()
	note1PSIDTSAttempt(id, fmt.Errorf("dial tcp timeout"))
	if ok, _ := allow1PSIDTSRotate(id); !ok {
		t.Fatal("网络错误不该记节流")
	}
	note1PSIDTSAttempt(id, fmt.Errorf("RotateCookies 1PSIDTS 返回 HTTP 401（x）"))
	if ok, _ := allow1PSIDTSRotate(id); ok {
		t.Fatal("401 应该记节流")
	}
}

func forgetSessionProof(id int64) {
	psidtsMu.Lock()
	delete(psidtsOKAt, id)
	psidtsMu.Unlock()
}

// 只有真换发出新 __Secure-1PSIDTS 才算会话活着的证明；只刷到 SIDCC、429、网络错误都不算，
// 也不作废已有证明；401/403 作废。
func TestNote1PSIDTSProof(t *testing.T) {
	const id int64 = -45
	t.Cleanup(func() { forgetSessionProof(id) })

	note1PSIDTSProof(id, []string{"__Secure-3PSIDTS", "SIDCC"}, nil)
	if sessionProvenAlive(id) {
		t.Fatal("没换发 __Secure-1PSIDTS 不能算证明")
	}
	note1PSIDTSProof(id, []string{"__Secure-1PSIDTS", "__Secure-3PSIDTS"}, nil)
	if !sessionProvenAlive(id) {
		t.Fatal("换发出 __Secure-1PSIDTS 应记为证明")
	}
	note1PSIDTSProof(id, nil, errors.New("RotateCookies 1PSIDTS 返回 HTTP 429: x"))
	note1PSIDTSProof(id, nil, errors.New("dial tcp timeout"))
	if !sessionProvenAlive(id) {
		t.Fatal("429、网络错误说明不了会话死活，不该作废证明")
	}
	note1PSIDTSProof(id, nil, errors.New("RotateCookies 1PSIDTS 返回 HTTP 403: x"))
	if sessionProvenAlive(id) {
		t.Fatal("哨兵被拒（403）要作废证明")
	}
}

func TestUniqueKeepOrder(t *testing.T) {
	got := uniqueKeepOrder([]string{"SIDCC", "__Secure-1PSIDTS", "SIDCC", "", "__Secure-1PSIDTS"})
	if strings.Join(got, ",") != "SIDCC,__Secure-1PSIDTS" {
		t.Fatalf("got %v", got)
	}
}

func TestMin1PSIDTSInterval(t *testing.T) {
	if min1PSIDTSInterval < 60*time.Second {
		t.Fatalf("地板太短会 429: %s", min1PSIDTSInterval)
	}
}

// #73 的原样响应体：等待秒数从 identity.hfcr 取；取不到或越界用默认轮转间隔。
func TestRotateRetryAfter(t *testing.T) {
	cases := []struct {
		body string
		want time.Duration
	}{
		{")]}'\n\n[[\"identity.hfcr\",600],[\"di\",12]]", 600 * time.Second},
		{")]}'\n\n[[\"identity.hfcr\",120]]", 120 * time.Second},
		{")]}'\n\n[[\"identity.hfcr\",5]]", defaultRotateInterval},
		{")]}'\n\n[[\"di\",12]]", defaultRotateInterval},
		{"", defaultRotateInterval},
	}
	for _, c := range cases {
		if got := rotateRetryAfter([]byte(c.body)); got != c.want {
			t.Errorf("rotateRetryAfter(%q) = %s, want %s", c.body, got, c.want)
		}
	}
}

func TestSIDCCBackoff(t *testing.T) {
	const id = 987654
	if sidccBackoffLeft(id) != 0 {
		t.Fatal("fresh account should not be in backoff")
	}
	noteSIDCCBackoff(id, time.Minute)
	if left := sidccBackoffLeft(id); left <= 50*time.Second || left > time.Minute {
		t.Fatalf("want ~1m backoff after 429, got %s", left)
	}
	noteSIDCCBackoff(id, -time.Second)
	if sidccBackoffLeft(id) != 0 {
		t.Fatal("backoff should end once the deadline passes")
	}
}

// 只有凭据被拒（401/403）才值得去打 /app 确认；网络错误、限流不触发（#106）。
func TestRotateErrIsAuth(t *testing.T) {
	cases := map[string]bool{
		"RotateCookies 1PSIDTS 返回 HTTP 401（Chrome 导出的 cookie 可能受设备绑定限制，建议用 Firefox 重新导出）: x": true,
		"RotateCookies 1PSIDTS 返回 HTTP 403: x":    true,
		"RotateCookies 1PSIDTS 返回 HTTP 429: x":    false,
		"SIDCC 保活被限流，5m0s 后再试":                    false,
		`Post "https://accounts.google.com": EOF`: false,
	}
	for msg, want := range cases {
		if got := rotateErrIsAuth(errors.New(msg)); got != want {
			t.Errorf("%q: got %v want %v", msg, got, want)
		}
	}
	if rotateErrIsAuth(nil) {
		t.Error("nil 不算")
	}
}
