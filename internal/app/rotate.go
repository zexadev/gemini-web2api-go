package app

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"
)

// 会话保活。同一条 POST /RotateCookies 有两种 payload，刷的不是同一族 cookie：
//
//  1. 哨兵 `[000,"-0000000000000000000"]`：无条件换发 `__Secure-1PSIDTS` /
//     `__Secure-3PSIDTS`。这是登录态真正的短命票（约 30 分钟），不刷就会被
//     当匿名。payload 必须是这串 JSPB（前导零合法、严格 JSON 非法），
//     json.Marshal 会变成 `[0,"…"]`，服务端不认。
//
//  2. 浏览器 iframe 那条：先 GET RotateCookiesPage 拿会话 id，再 POST
//     `[658,"<id>"]`。只刷新 SIDCC / `__Secure-1PSIDCC` / `__Secure-3PSIDCC`，
//     间隔由页面 init(...) 最后一个参数给出（实测 600 秒）。哨兵在续的号不发
//     这条（见 rotateAccount）。
//
// 以前只做了第 2 条，所以号大概半小时就死（issue #6）。Chrome 新版本还有
// DBSC 设备绑定（GET /RotateBoundCookies + 签名 JWT），那条我们复刻不了；
// 哨兵这条对 Firefox 导出、以及未绑定设备的会话有效。Chrome 导出的号如果
// 反复 401，换 Firefox 重新登录再导出。

const (
	rotatePageURL = "https://accounts.google.com/RotateCookiesPage" +
		"?og_pid=658&rot=3&origin=https%3A%2F%2Fgemini.google.com&exp_id=0"
	rotatePostURL = "https://accounts.google.com/RotateCookies"
	// og_pid 是产品标识，Gemini 固定 658；它既作为上面页面的 query，也回显在页面里。
	rotateProductID = 658
	// 服务端没给出间隔时的兜底值。
	defaultRotateInterval = 10 * time.Minute
	// 启动后尽快刷一次：导入时 cookie 可能已经快到期，干等 10 分钟会直接过期。
	firstRotateDelay = 15 * time.Second
	// 哨兵 payload。前导零是故意的，见文件头。
	rotate1PSIDTSBody = `[000,"-0000000000000000000"]`
	// 打太勤会 429。Gemini-API / notebooklm-py 都用 60 秒地板。
	min1PSIDTSInterval = 60 * time.Second
	// 哨兵换发成功之后多久之内，算这个号的会话「刚证明过还活着」（见 sessionProvenAlive）。
	// 取一个轮转间隔（10 分钟）再加余量：定时保活正常在跑时，证明不会在两轮之间断档。
	sessionAliveWindow = 15 * time.Minute
)

// 刷新 1PSIDTS 只带这一对。多带实测会 401。
var rotate1PSIDTSCookies = []string{"__Secure-1PSID", "__Secure-1PSIDTS"}

var (
	psidtsMu     sync.Mutex
	psidtsLastAt = map[int64]time.Time{}
	// psidtsOKAt 是每个号最近一次哨兵真的换发出新 __Secure-1PSIDTS 的时间，之后哨兵被拒
	// （401/403）就删掉。psidtsLastAt 连 401、429 也记，不能拿来当证明。只存内存，重启后
	// 没有记录，按「没证明」处理。
	psidtsOKAt = map[int64]time.Time{}
)

// 页面里形如：init('4162200486104360679', 658.0, 0.0, 0.0, 600.0)
// 第一个参数是这个会话的标识，最后一个是下次轮转的间隔秒数。
var rotateInitRe = regexp.MustCompile(`init\('([^']{4,64})'\s*,\s*([0-9.]+)\s*,[^)]*?([0-9.]+)\s*\)`)

// rotateAccount 给一个账号做一次保活：先用哨兵刷 1PSIDTS；哨兵没在续这个号时再刷 SIDCC。
// 返回服务端建议的下次间隔，以及这一轮实际刷新的 cookie 名。
func rotateAccount(a CookieAccount) (time.Duration, []string, error) {
	proxyURL, _, err := resolveSecondaryProxy(a.ProxyID)
	if err != nil {
		return defaultRotateInterval, nil, err
	}

	cookie := a.Cookie
	var names []string
	var psidtsErr, sidccErr error
	interval := defaultRotateInterval

	c2, n, err := tryRotate1PSIDTS(a.ID, cookie, proxyURL)
	if err != nil {
		psidtsErr = err
		logf("[rotate] 账号 #%d 刷新 1PSIDTS 失败: %v", a.ID, err)
	} else {
		cookie = c2
		names = append(names, n...)
	}

	if sessionProvenAlive(a.ID) {
		// 哨兵在续这个号（刚换发出 1PSIDTS、之后没被拒），SIDCC 那条不发（#136）：
		//   - 续命靠的是 1PSIDTS。只刷 SIDCC、每 10 分钟一次的号照样 92 分钟死；
		//     哨兵的响应里本来也带新的 __Secure-1PSIDCC。
		//   - 紧跟在哨兵成功后面发的这条，issue 里贴过的日志全是同一秒 429
		//     （identity.hfcr 600）；#136 两天 240 次没成过一次，号一直正常。
		//     结果从来没被用上，只多两个请求和一行限流日志。
		// 哨兵用不上的号照旧发：没有 __Secure-1PSID 的，哨兵被 401/403 的（Chrome
		// 设备绑定号，sessionProvenAlive 永远为假）。
	} else if left := sidccBackoffLeft(a.ID); left > 0 {
		// 不发请求。记成错误，只在 1PSIDTS 也没刷到时才返回，面板按钮据此不显示「保活成功」。
		sidccErr = fmt.Errorf("SIDCC 保活被限流，%s 后再试", left.Round(time.Second))
	} else {
		c3, iv, n2, err := rotateSIDCC(cookie, proxyURL)
		var rl *rotateRateLimitedError
		switch {
		case errors.As(err, &rl):
			sidccErr = err
			noteSIDCCBackoff(a.ID, rl.RetryAfter)
			logf("[rotate] 账号 #%d SIDCC 保活被限流（RotateCookies 429），%s 内不再请求",
				a.ID, rl.RetryAfter)
		case err != nil:
			sidccErr = err
			logf("[rotate] 账号 #%d SIDCC 保活失败: %v", a.ID, err)
		default:
			cookie = c3
			names = append(names, n2...)
			if iv > 0 {
				interval = iv
			}
		}
	}

	names = uniqueKeepOrder(names)
	if cookie != a.Cookie {
		old := a.Cookie
		updateAccountCookie(a.ID, cookie)
		invalidateXSRF(old)
	}
	if len(names) > 0 {
		logf("[rotate] 账号 #%d 刷新了 %s", a.ID, strings.Join(names, ", "))
	}
	// 两条路都失败才算失败。1PSIDTS 刷到了但 iframe 页没 init，仍然是续命成功。
	if cookie == a.Cookie && len(names) == 0 {
		if psidtsErr != nil {
			return 0, nil, psidtsErr
		}
		if sidccErr != nil {
			return 0, nil, sidccErr
		}
	}
	return interval, names, nil
}

// tryRotate1PSIDTS 用哨兵 payload 换发 1PSIDTS。没 __Secure-1PSID 或距上次不足
// 60 秒就跳过（不算失败）。
func tryRotate1PSIDTS(id int64, cookie, proxyURL string) (string, []string, error) {
	if cookieValue(cookie, "__Secure-1PSID") == "" {
		return cookie, nil, nil
	}
	if ok, _ := allow1PSIDTSRotate(id); !ok {
		logf("[rotate] 账号 #%d 跳过 1PSIDTS 刷新（距上次不足 %s，避免 429）", id, min1PSIDTSInterval)
		return cookie, nil, nil
	}
	c2, names, err := rotate1PSIDTS(cookie, proxyURL)
	note1PSIDTSAttempt(id, err)
	note1PSIDTSProof(id, names, err)
	if err != nil {
		return cookie, nil, err
	}
	return c2, names, nil
}

func allow1PSIDTSRotate(id int64) (bool, time.Duration) {
	psidtsMu.Lock()
	defer psidtsMu.Unlock()
	last := psidtsLastAt[id]
	if last.IsZero() {
		return true, 0
	}
	elapsed := time.Since(last)
	if elapsed >= min1PSIDTSInterval {
		return true, 0
	}
	return false, min1PSIDTSInterval - elapsed
}

func note1PSIDTSAttempt(id int64, err error) {
	// 成功、401/403、429 都记时间，避免紧接着再打。网络错误不记，允许立刻重试。
	if err != nil {
		msg := err.Error()
		if !strings.Contains(msg, "HTTP 401") &&
			!strings.Contains(msg, "HTTP 403") &&
			!strings.Contains(msg, "HTTP 429") {
			return
		}
	}
	psidtsMu.Lock()
	psidtsLastAt[id] = time.Now()
	psidtsMu.Unlock()
}

// note1PSIDTSProof 记下这次哨兵能不能证明会话还活着：响应里换发了新的
// __Secure-1PSIDTS 就记时间；401/403 说明票被拒，删掉旧证明；429、网络错误、
// 200 但没换发都说明不了什么，不动。
func note1PSIDTSProof(id int64, names []string, err error) {
	psidtsMu.Lock()
	defer psidtsMu.Unlock()
	if err != nil {
		if msg := err.Error(); strings.Contains(msg, "HTTP 401") || strings.Contains(msg, "HTTP 403") {
			delete(psidtsOKAt, id)
		}
		return
	}
	for _, n := range names {
		if n == "__Secure-1PSIDTS" {
			psidtsOKAt[id] = time.Now()
			return
		}
	}
}

// sessionProvenAlive 判断这个号的会话是不是刚证明过还活着：最近一次换发成功在
// sessionAliveWindow 之内，且之后哨兵没被拒过。
//
// 判据的依据：哨兵对死票回 401（Firefox 号关窗 A/B 实测，票一断就 401、救不回来），
// 能换发出新票说明 Google 那边这个登录会话是活的。Chrome 设备绑定号哨兵一直 401，
// 永远没有证明，跟没有这个判据时一样。
func sessionProvenAlive(id int64) bool {
	psidtsMu.Lock()
	defer psidtsMu.Unlock()
	t, ok := psidtsOKAt[id]
	return ok && time.Since(t) < sessionAliveWindow
}

// rotate1PSIDTS POST 哨兵 payload，把响应里的 Set-Cookie 合并回完整 cookie 串。
func rotate1PSIDTS(cookie, proxyURL string) (string, []string, error) {
	subset := cookieSubset(cookie, rotate1PSIDTSCookies)
	headers := map[string]string{
		"Accept":         "*/*",
		"Content-Type":   "application/json",
		"Origin":         "https://accounts.google.com",
		"Cookie":         subset,
		"Cache-Control":  "no-cache",
		"Pragma":         "no-cache",
		"Sec-Fetch-Dest": "empty",
		"Sec-Fetch-Mode": "cors",
		"Sec-Fetch-Site": "same-origin",
	}
	status, setCookie, respBody, err := rotatePost(rotatePostURL, headers, []byte(rotate1PSIDTSBody), proxyURL)
	if err != nil {
		return cookie, nil, err
	}
	if status == 401 || status == 403 {
		return cookie, nil, fmt.Errorf("RotateCookies 1PSIDTS 返回 HTTP %d（Chrome 导出的 cookie 可能受设备绑定限制，建议用 Firefox 重新导出）: %s",
			status, truncate(string(respBody), 120))
	}
	if status != 200 {
		return cookie, nil, fmt.Errorf("RotateCookies 1PSIDTS 返回 HTTP %d: %s", status, truncate(string(respBody), 120))
	}
	merged := mergeSetCookie(cookie, setCookie)
	return merged, setCookieNames(setCookie), nil
}

// rotateSIDCC 走浏览器 iframe 那条：GET 轮转页拿会话 id，再 POST [658, id]。
func rotateSIDCC(cookie, proxyURL string) (string, time.Duration, []string, error) {
	id, interval, pageSet, err := fetchRotateParams(cookie, proxyURL)
	if err != nil {
		return cookie, 0, nil, err
	}
	cookie = mergeSetCookie(cookie, pageSet)

	body := fmt.Sprintf(`[%d,"%s"]`, rotateProductID, id)
	headers := rotatePostHeaders()
	headers["Cookie"] = cookie
	status, setCookie, respBody, err := rotatePost(rotatePostURL, headers, []byte(body), proxyURL)
	if err != nil {
		return cookie, 0, nil, err
	}
	if status == 429 {
		return cookie, 0, nil, &rotateRateLimitedError{RetryAfter: rotateRetryAfter(respBody)}
	}
	if status != 200 {
		return cookie, 0, nil, fmt.Errorf("RotateCookies 返回 HTTP %d: %s", status, truncate(string(respBody), 120))
	}
	cookie = mergeSetCookie(cookie, setCookie)
	names := setCookieNames(append(append([]string{}, pageSet...), setCookie...))
	return cookie, interval, names, nil
}

// rotateRateLimitedError 是 RotateCookies 回 429。实测响应体
// `)]}'\n\n[["identity.hfcr",600],["di",12]]`，600 当作要等的秒数（跟页面给的轮转间隔同值）。
type rotateRateLimitedError struct{ RetryAfter time.Duration }

func (e *rotateRateLimitedError) Error() string {
	return fmt.Sprintf("RotateCookies 返回 HTTP 429（%s 后再试）", e.RetryAfter)
}

var rotateRetryAfterRe = regexp.MustCompile(`"identity\.hfcr"\s*,\s*([0-9]+)`)

// rotateRetryAfter 从 429 响应体里取等待秒数，取不到或越界就用默认轮转间隔。
func rotateRetryAfter(body []byte) time.Duration {
	if m := rotateRetryAfterRe.FindSubmatch(body); m != nil {
		if sec, err := strconv.Atoi(string(m[1])); err == nil && sec >= 60 && sec <= 3600 {
			return time.Duration(sec) * time.Second
		}
	}
	return defaultRotateInterval
}

var (
	sidccMu       sync.Mutex
	sidccResumeAt = map[int64]time.Time{}
)

func noteSIDCCBackoff(id int64, d time.Duration) {
	sidccMu.Lock()
	sidccResumeAt[id] = time.Now().Add(d)
	sidccMu.Unlock()
}

// sidccBackoffLeft 返回还要等多久，不在退避中返回 0。
func sidccBackoffLeft(id int64) time.Duration {
	sidccMu.Lock()
	defer sidccMu.Unlock()
	if left := time.Until(sidccResumeAt[id]); left > 0 {
		return left
	}
	return 0
}

func uniqueKeepOrder(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// setCookieNames 把 Set-Cookie 头里的名字抽出来去重，只用于日志。
func setCookieNames(headers []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, h := range headers {
		name := h
		if i := strings.Index(name, "="); i > 0 {
			name = name[:i]
		}
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// fetchRotateParams 抓 RotateCookiesPage，取会话标识、服务端指定的间隔，以及这一发
// 自己带回的 Set-Cookie。
func fetchRotateParams(cookie, proxyURL string) (string, time.Duration, []string, error) {
	status, setCookie, body, err := rotateGet(rotatePageURL, cookie, proxyURL)
	if err != nil {
		return "", 0, nil, err
	}
	if status != 200 {
		return "", 0, nil, fmt.Errorf("取轮转页返回 HTTP %d", status)
	}
	m := rotateInitRe.FindSubmatch(body)
	if m == nil {
		// 页面拿到了却没有 init(...)，最可能是 cookie 已失效跳到了登录页。
		return "", 0, nil, fmt.Errorf("轮转页里没有 init(...)（cookie 可能已失效）")
	}
	id := string(m[1])
	interval := defaultRotateInterval
	if sec, e := strconv.ParseFloat(string(m[3]), 64); e == nil && sec >= 60 && sec <= 3600 {
		interval = time.Duration(sec) * time.Second
	}
	return id, interval, setCookie, nil
}

// 下面两组 header 逐项抄自抓包（wireHeaders，不是 headers —— 后者不含 cookie）。
// 抓包里还有 sec-ch-ua-arch / -bitness / -form-factors / -full-version-list /
// -model / -platform-version / -wow64 和 x-browser-* / x-client-data /
// x-chrome-id-consistency-request，那些是 Chrome 自己贴的浏览器身份，我们贴了反而
// 会跟 TLS 指纹对不上，所以不贴。

// rotateGet 取轮转页。它在浏览器里是个 iframe 导航，所以 sec-fetch 那组跟普通
// XHR 完全不同（dest=iframe / mode=navigate / site=same-site），别套用默认值。
func rotateGet(url, cookie, proxyURL string) (int, []string, []byte, error) {
	return rotateTransport("GET", url, map[string]string{
		"Cookie":                    cookie,
		"Accept":                    "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7",
		"Referer":                   "https://gemini.google.com/",
		"Sec-Fetch-Dest":            "iframe",
		"Sec-Fetch-Mode":            "navigate",
		"Sec-Fetch-Site":            "same-site",
		"Sec-Fetch-User":            "?1",
		"Upgrade-Insecure-Requests": "1",
		"Priority":                  "u=0, i",
	}, nil, proxyURL)
}

// rotatePostHeaders 是 POST /RotateCookies 那一发的完整头，调用方只补 Cookie。
func rotatePostHeaders() map[string]string {
	return map[string]string{
		"Accept":         "*/*",
		"Content-Type":   "application/json",
		"Origin":         "https://accounts.google.com",
		"Referer":        rotatePageURL,
		"Cache-Control":  "no-cache",
		"Pragma":         "no-cache",
		"Priority":       "u=1, i",
		"Sec-Fetch-Dest": "empty",
		"Sec-Fetch-Mode": "same-origin",
		"Sec-Fetch-Site": "same-origin",
	}
}

func rotatePost(url string, headers map[string]string, body []byte, proxyURL string) (
	int, []string, []byte, error) {
	return rotateTransport("POST", url, headers, body, proxyURL)
}

// rotateTransport 是保活两条请求实际走的发送函数，测试换成假的上游，不碰网络。
var rotateTransport = rotateDo

// rotateDo 走跟正式请求同一个出口：保活从别的 IP 发，等于告诉上游这个会话在两处活动。
//
// 两条传输路径共用同一份 header。以前只有走代理那条调 applyChromeHeaders，直连那条
// 连 User-Agent 都不发 —— 同一个账号在上游看来会因为走没走代理而呈现两种客户端。
func rotateDo(method, url string, headers map[string]string, body []byte, proxyURL string) (
	int, []string, []byte, error) {
	var rdr io.Reader
	if body != nil {
		rdr = strings.NewReader(string(body))
	}
	merged := map[string]string{
		"User-Agent":      currentBrowserUA(),
		"Accept-Language": "en-US,en;q=0.9",
	}
	if !isFirefoxProfile() {
		for k, v := range chromeClientHints() {
			merged[k] = v
		}
	}
	for k, v := range headers {
		merged[k] = v
	}
	if proxyURL != "" {
		req, err := http.NewRequest(method, url, rdr)
		if err != nil {
			return 0, nil, nil, err
		}
		for k, v := range merged {
			req.Header.Set(k, v)
		}
		resp, err := getStdlibClient(proxyURL).Do(req)
		if err != nil {
			return 0, nil, nil, err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Values("Set-Cookie"), b, err
	}
	req, err := fhttp.NewRequest(method, url, rdr)
	if err != nil {
		return 0, nil, nil, err
	}
	for k, v := range merged {
		req.Header.Set(k, v)
	}
	resp, err := getTLSClient().Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Values("Set-Cookie"), b, err
}

// rotateAllAccounts 给池子里每个启用的账号做一次保活，返回下次该等多久。
//
// 保活失败本身**不计入健康度**：保活打的是 accounts.google.com，跟对话能不能用
// 是两码事。Chrome 导出的号保活一直 401，cookie 却还能用两小时左右，直接按 401
// 计数会把它们提前停掉。
//
// 但 401/403 说明凭据可能已经没了，这时打一次 /app 确认（checkAccountCookie，
// 跟面板「检测」同一个判据）：没有 SNlM0e 才记失败，连续 3 次自动停用；页面正常
// 就清零。之前保活 401 一概不管，死号一直显示健康、继续被挑中（#106）。
func rotateAllAccounts() time.Duration {
	next := defaultRotateInterval
	for _, a := range accountList() {
		if a.Status != "enabled" {
			continue
		}
		iv, _, err := rotateAccount(a)
		if err != nil {
			logf("[rotate] 账号 #%d 保活失败: %v", a.ID, err)
			if rotateErrIsAuth(err) {
				if c := checkAccountCookie(a); !c.OK {
					logf("[rotate] 账号 #%d 保活被拒后检测登录态：%s", a.ID, c.Detail)
				}
			}
			continue
		}
		if iv > 0 {
			next = iv
		}
	}
	return next
}

// rotateErrIsAuth 判断保活失败是不是凭据被拒（401/403），而不是网络错误或限流。
func rotateErrIsAuth(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "HTTP 401") || strings.Contains(msg, "HTTP 403")
}
