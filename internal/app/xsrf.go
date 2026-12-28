package app

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"
)

// Gemini 在带登录 cookie 时要求 batchexecute 请求多带一个表单字段 at（XSRF token），
// 不带就直接 400，响应体形如 [["er",...,400,...,[{"48448350":["xsrf", ...]}]]]。
// 匿名请求不需要它，所以这个坑一直没暴露——一挂上有效 cookie，所有请求立刻全挂。
//
// token 来自 /app 页面 HTML 里的 "SNlM0e":"<token>:<毫秒时间戳>"，跟 cookie 会话
// 绑定，所以按 cookie 分别缓存。实测同一 token 可以复用，过期后服务端还是回 xsrf
// 错误，调用方拿到这个错要 invalidate 再取一次。
var (
	xsrfMu      sync.Mutex
	xsrfCache   = map[string]xsrfEntry{}
	xsrfFlights = map[string]*xsrfFlight{}
	xsrfGen     uint64
)

type xsrfFlight struct {
	done chan struct{}
	e    xsrfEntry
	err  error
}

var errMissingXSRFToken = errors.New("no SNlM0e in page (cookie expired or not signed in)")

type xsrfEntry struct {
	token   string
	pushID  string // 上传文件用的 Push-ID 头
	pctx    string // 上传文件用的 X-Client-Pctx 头
	fetched time.Time
	// refreshing：后台提前刷新已经在跑，别再起第二个。
	refreshing bool
}

// 页面上的 token 没写明有效期，取个保守值定期重取。
//
// 满 xsrfRefreshAhead 之后命中缓存的请求照常拿旧 token 立刻返回，同时在后台重抓一次
// （#112）：否则每过 20 分钟就有一个真实请求要同步等 /app，走代理时多 0.6-1.2 秒。
// 只由真实请求触发，不定时巡检——没有流量的号不该被一直打 /app。
const (
	xsrfTTL          = 20 * time.Minute
	xsrfRefreshAhead = 15 * time.Minute
)

// fetchAppTokensFn / fetchPageTokensFn 便于测试替换。
var (
	fetchAppTokensFn  = fetchAppTokens
	fetchPageTokensFn = fetchPageTokens
)

// Gemini 页面按浏览器/账号语言返回不同文案。我们只依赖页面里的稳定 JSON 字段
// (SNlM0e/qKIAYe/Ylro7b/cfb2h)，不依赖任何可见文案；同时所有页面和 API 请求都带
// hl=en + Accept-Language: en，避免账号语言把页面切成别的语言。
const geminiUILocale = "en"

// geminiPageURL is the localized web-app page. Token fields are language-independent,
// but forcing English keeps regexes, fixture diffs and error diagnostics stable.
func geminiPageURL(authuser int) string {
	return geminiBase(authuser) + "/app?hl=" + geminiUILocale
}

var snlm0eRe = regexp.MustCompile(`"SNlM0e"\s*:\s*"([^"]{10,200})"`)

// 上传要的两个页面参数，跟 XSRF token 同页取，省一次页面请求。
var pushIDRe = regexp.MustCompile(`"qKIAYe"\s*:\s*"([^"]{4,400})"`)

var pctxRe = regexp.MustCompile(`"Ylro7b"\s*:\s*"([^"]{4,400})"`)

// cookieKey 用 cookie 的短摘要当缓存键，避免把整串凭证塞进 map key。
func cookieKey(cookie string) string {
	sum := sha1.Sum([]byte(cookie))
	return hex.EncodeToString(sum[:8])
}

// xsrfKey 是缓存键：cookie 摘要 + 账号序号。同一串 cookie 里登着好几个号时，
// 每个号（/u/N）页面给的 SNlM0e 不一样，拿错号的 token 发请求直接 400。
func xsrfKey(cookie string, authuser int) string {
	return cookieKey(cookie) + "/" + strconv.Itoa(authuser)
}

// geminiBase 是某个账号序号对应的 gemini.google.com 前缀。
//
// 浏览器多号登录时 cookie 只有一份，选哪个号看请求路径：/u/N/ 落到第 N 个号，
// 裸路径落到默认号（等同 /u/0/）。实测 StreamGenerate 和 batchexecute 都认路径，
// X-Goog-AuthUser 头被忽略（裸路径 + 头写 1，会话照样落在默认号）。
func geminiBase(authuser int) string {
	if authuser > 0 {
		return "https://gemini.google.com/u/" + strconv.Itoa(authuser)
	}
	return "https://gemini.google.com"
}

// invalidateXSRF 丢掉某个 cookie 的缓存 token，下次取会重新抓页面。
// 同一串 cookie 的各个账号序号一起作废：cookie 一变（轮转）或 token 被拒，
// 哪个号的缓存都不该再信。
func invalidateXSRF(cookie string) {
	if cookie == "" {
		return
	}
	xsrfMu.Lock()
	xsrfGen++
	for n := 0; n <= maxAuthUser; n++ {
		k := xsrfKey(cookie, n)
		delete(xsrfCache, k)
		delete(xsrfFlights, "xsrf:"+k)
		delete(xsrfFlights, "upload:"+k)
	}
	xsrfMu.Unlock()
}

// sharedXSRFError 包住「等别的请求那次 /app 抓取」拿到的错误。只有真去抓的那个请求
// 记失败（markXSRFFailure 见到它就跳过）：一次抓取只是一次观察，N 个请求一起等它，
// 失败了不能记 N 次——连续 3 次就自动停用，一次偶发失败会直接把号停掉。
type sharedXSRFError struct{ err error }

func (e *sharedXSRFError) Error() string { return e.err.Error() }
func (e *sharedXSRFError) Unwrap() error { return e.err }

// doXSRFFlight 合并同一 key 在冷缓存上的并发 /app 抓取，避免多请求或并发附件上传重复打页面。
func doXSRFFlight(flightKey string, fn func() (xsrfEntry, error)) (xsrfEntry, error) {
	xsrfMu.Lock()
	if f, ok := xsrfFlights[flightKey]; ok {
		xsrfMu.Unlock()
		<-f.done
		if f.err != nil {
			return f.e, &sharedXSRFError{err: f.err}
		}
		return f.e, nil
	}
	f := &xsrfFlight{done: make(chan struct{})}
	xsrfFlights[flightKey] = f
	xsrfMu.Unlock()

	defer func() {
		xsrfMu.Lock()
		if xsrfFlights[flightKey] == f {
			delete(xsrfFlights, flightKey)
		}
		xsrfMu.Unlock()
		close(f.done)
	}()

	// fn 中途 panic 时 defer 照样 close(done)，等待者会读到这个默认错误，
	// 不会拿到空 token 当成功。
	f.err = errXSRFFlightAborted
	f.e, f.err = fn()
	return f.e, f.err
}

var errXSRFFlightAborted = errors.New("XSRF page fetch aborted")

// getXSRF 取该 cookie（第 authuser 个号）对应的 XSRF token；命中缓存且没过期就直接返回。
// cookie 为空（匿名）时返回空串——匿名请求不需要这个字段。
func getXSRF(cookie string, authuser int, proxyURL string) (string, error) {
	if cookie == "" {
		return "", nil
	}
	key := xsrfKey(cookie, authuser)

	xsrfMu.Lock()
	if e, ok := xsrfCache[key]; ok && time.Since(e.fetched) < xsrfTTL {
		if time.Since(e.fetched) >= xsrfRefreshAhead && !e.refreshing {
			e.refreshing = true
			xsrfCache[key] = e
			go refreshXSRF(key, cookie, authuser, proxyURL)
		}
		xsrfMu.Unlock()
		return e.token, nil
	}
	gen := xsrfGen
	xsrfMu.Unlock()

	e, err := doXSRFFlight("xsrf:"+key, func() (xsrfEntry, error) {
		return fetchAppTokensFn(cookie, authuser, proxyURL)
	})
	if err != nil {
		return "", err
	}
	xsrfMu.Lock()
	if xsrfGen == gen {
		xsrfCache[key] = e
	}
	xsrfMu.Unlock()
	return e.token, nil
}

// refreshXSRF 是 getXSRF 的后台提前刷新。失败只清掉 refreshing 标记：旧 token 还在 TTL 内
// 照常用，到期后由下一个请求同步重抓，跟原来一样报错。
func refreshXSRF(key, cookie string, authuser int, proxyURL string) {
	fresh, err := fetchAppTokensFn(cookie, authuser, proxyURL)
	xsrfMu.Lock()
	defer xsrfMu.Unlock()
	if err != nil {
		if cur, ok := xsrfCache[key]; ok {
			cur.refreshing = false
			xsrfCache[key] = cur
		}
		logf("[xsrf] 后台提前刷新失败，旧 token 继续用到过期: %v", err)
		return
	}
	xsrfCache[key] = fresh
}

// getUploadTokens 取上传要用的 Push-ID / X-Client-Pctx，不要求页面里有 SNlM0e。
// 缓存里有完整条目（带 XSRF）时直接用，省一次抓页面。
func getUploadTokens(cookie string, authuser int, proxyURL string) (pushID, pctx string, err error) {
	key := xsrfKey(cookie, authuser)

	xsrfMu.Lock()
	if e, ok := xsrfCache[key]; ok && e.pushID != "" && time.Since(e.fetched) < xsrfTTL {
		xsrfMu.Unlock()
		return e.pushID, e.pctx, nil
	}
	gen := xsrfGen
	xsrfMu.Unlock()

	e, err := doXSRFFlight("upload:"+key, func() (xsrfEntry, error) {
		return fetchPageTokensFn(cookie, authuser, proxyURL)
	})
	if err != nil {
		return "", "", err
	}
	if e.pushID == "" {
		return "", "", fmt.Errorf("no Push-ID in page (cannot upload files)")
	}
	// 没有 SNlM0e 的条目不进缓存，否则 getXSRF 会拿到空 token 当成功。
	if e.token != "" {
		xsrfMu.Lock()
		if xsrfGen == gen {
			xsrfCache[key] = e
		}
		xsrfMu.Unlock()
	}
	return e.pushID, e.pctx, nil
}

// appPageHeaders 是 GET /app 这种「打开网页」请求的 header：浏览器地址栏打开页面是
// document / navigate，不是页面里发的 XHR（empty / cors）。抓 token 和匿名拿会话都用它，
// 盖在 writeBrowserHeaders 的 XHR 默认值上面。
func appPageHeaders() map[string]string {
	return map[string]string{
		"Accept":                    "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8",
		"Accept-Language":           "en-US,en;q=0.9",
		"Upgrade-Insecure-Requests": "1",
		"Sec-Fetch-Dest":            "document",
		"Sec-Fetch-Mode":            "navigate",
		"Sec-Fetch-Site":            "none",
	}
}

// fetchAppPage 抓 gemini.google.com/app 的 HTML。
// 走跟主请求相同的出口：配了代理走 stdlib，没配走 tls-client，
// 免得页面里取到的 token 和后续请求来自两个不同 IP。
// cookie 传空串就是匿名抓（页面照样返回，只是没有登录态字段）。
// authuser>0 抓 /u/N/app，页面里的 token 才是第 N 个号的。
func fetchAppPage(cookie string, authuser int, proxyURL string) ([]byte, error) {
	pageURL := geminiPageURL(authuser)
	headers := appPageHeaders()
	if cookie != "" {
		headers["Cookie"] = cookie
	}

	var body []byte
	if proxyURL != "" {
		req, err := http.NewRequest("GET", pageURL, nil)
		if err != nil {
			return nil, err
		}
		applyChromeHeaders(req)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := getStdlibClient(proxyURL).Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return nil, appPageError(resp.StatusCode, resp.Header.Get("Location"), cookie)
		}
		body, err = io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}
	} else {
		req, err := fhttp.NewRequest("GET", pageURL, nil)
		if err != nil {
			return nil, err
		}
		applyBrowserFHeaders(req)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := getTLSClient().Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return nil, appPageError(resp.StatusCode, resp.Header.Get("Location"), cookie)
		}
		body, err = io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}
	}
	return body, nil
}

// fetchAppTokens 抓 /app 取三个 token；带 cookie 却没有 SNlM0e = cookie 已失效被当成匿名，报错。
func fetchAppTokens(cookie string, authuser int, proxyURL string) (xsrfEntry, error) {
	e, err := fetchPageTokens(cookie, authuser, proxyURL)
	if err != nil {
		return xsrfEntry{}, err
	}
	if e.token == "" && cookie != "" {
		return xsrfEntry{}, errMissingXSRFToken
	}
	return e, nil
}

// fetchPageTokens 抓 /app 取 token，缺 SNlM0e 不报错（只取上传参数时用）。
func fetchPageTokens(cookie string, authuser int, proxyURL string) (xsrfEntry, error) {
	body, err := fetchAppPage(cookie, authuser, proxyURL)
	if err != nil {
		return xsrfEntry{}, err
	}
	e := xsrfEntry{fetched: time.Now()}
	if m := snlm0eRe.FindSubmatch(body); m != nil {
		e.token = string(m[1])
	}
	if p := pushIDRe.FindSubmatch(body); p != nil {
		e.pushID = string(p[1])
	}
	if p := pctxRe.FindSubmatch(body); p != nil {
		e.pctx = string(p[1])
	}
	return e, nil
}

// isXSRFError 判断上游 400 是不是 XSRF token 的问题。
// 响应体形如：[["er",null,...,400,...,[{"48448350":["xsrf","<新token>",...]}]]]
func isXSRFError(raw string) bool {
	return strings.Contains(raw, `"xsrf"`)
}

// appPageStatusError 是抓 /app 拿到非 200 时的错误，带上重定向目标。
//
// 两个 client 都不跟随重定向，所以 302 本身说明不了原因：跳 accounts.google.com
// 是登录态没了，跳 www.google.com/sorry/ 是出口被 Google 拦，跟 cookie 无关。
// 只留 host+path：/sorry 的 query 里有长串 continue/q 参数，进日志和面板没用。
// 文本仍以 "fetch /app: HTTP <code>" 开头，按子串判 "HTTP 302" 的地方不受影响。
// appPageBlockKind classifies non-200 /app responses so account-level blocks
// (suspended, consent-gated, region/Workspace unavailable) are distinguished
// from expired login cookies and exit-IP blocks (/sorry, 429).
type appPageBlockKind string

const (
	appPageBlockNone        appPageBlockKind = ""
	appPageBlockLogin       appPageBlockKind = "login_required"
	appPageBlockSuspended   appPageBlockKind = "account_suspended"
	appPageBlockConsent     appPageBlockKind = "consent_required"
	appPageBlockUnavailable appPageBlockKind = "gemini_unavailable"
	appPageBlockExit        appPageBlockKind = "exit_blocked"
)

func classifyAppPageRedirect(status int, loc string) appPageBlockKind {
	lower := strings.ToLower(loc)
	if status == 429 || strings.HasPrefix(lower, "www.google.com/sorry") || strings.HasPrefix(lower, "google.com/sorry") {
		return appPageBlockExit
	}
	if status < 300 || status >= 400 || lower == "" {
		return appPageBlockNone
	}
	switch {
	case strings.HasPrefix(lower, "consent.google.com"), strings.HasPrefix(lower, "consent.youtube.com"):
		return appPageBlockConsent
	case strings.HasPrefix(lower, "support.google.com/accounts/answer/40695"),
		(strings.HasPrefix(lower, "accounts.google.com") &&
			(strings.Contains(lower, "/disabled") || strings.Contains(lower, "/disabledaccount") || strings.Contains(lower, "/suspended"))):
		return appPageBlockSuspended
	case strings.HasPrefix(lower, "gemini.google.com/unavailable"),
		strings.HasPrefix(lower, "gemini.google.com/unsupported"),
		strings.HasPrefix(lower, "gemini.google.com/app/unavailable"),
		strings.HasPrefix(lower, "gemini.google.com/faq"),
		strings.HasPrefix(lower, "gds.google.com"):
		return appPageBlockUnavailable
	case strings.HasPrefix(lower, "accounts.google.com"):
		return appPageBlockLogin
	default:
		return appPageBlockNone
	}
}

type appPageStatusError struct {
	Status   int
	Location string // host+path，没有 Location 头时为空
	// MissingOSID：跳的是登录页，且 cookie 里没有 OSID。2026-11-21 实测去掉 OSID
	// 就 302 到 ServiceLogin?osid=1，带上就 200，所以这种组合直接点名缺 OSID。
	MissingOSID bool
	BlockKind   appPageBlockKind
}

// appPageError 在 newAppPageStatusError 之上补 MissingOSID 判断（要看 cookie）。
func appPageError(status int, location, cookie string) *appPageStatusError {
	e := newAppPageStatusError(status, location)
	e.MissingOSID = cookie != "" && e.BlockKind == appPageBlockLogin &&
		!hasCookieName(cookie, "OSID")
	return e
}

func newAppPageStatusError(status int, location string) *appPageStatusError {
	e := &appPageStatusError{Status: status}
	if location != "" {
		if u, err := url.Parse(location); err == nil {
			e.Location = u.Host + u.Path
		} else {
			e.Location = location
		}
	}
	e.BlockKind = classifyAppPageRedirect(status, e.Location)
	return e
}

func (e *appPageStatusError) Error() string {
	if e.MissingOSID {
		return fmt.Sprintf("fetch /app: HTTP %d -> %s (cookie 缺 OSID)", e.Status, e.Location)
	}
	switch e.BlockKind {
	case appPageBlockSuspended:
		return fmt.Sprintf("fetch /app: HTTP %d -> %s (account suspended)", e.Status, e.Location)
	case appPageBlockConsent:
		return fmt.Sprintf("fetch /app: HTTP %d -> %s (consent required)", e.Status, e.Location)
	case appPageBlockUnavailable:
		return fmt.Sprintf("fetch /app: HTTP %d -> %s (Gemini unavailable for account/region)", e.Status, e.Location)
	}
	if e.Location != "" {
		return fmt.Sprintf("fetch /app: HTTP %d -> %s", e.Status, e.Location)
	}
	return fmt.Sprintf("fetch /app: HTTP %d", e.Status)
}
