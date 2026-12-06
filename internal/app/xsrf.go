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
	xsrfMu    sync.Mutex
	xsrfCache = map[string]xsrfEntry{}
)

var (
	errMissingXSRFToken = errors.New("no SNlM0e in page (legacy XSRF token unavailable)")
	errAccountSignedOut = errors.New("page reports signed out (Lz8rbb=false)")
)

type xsrfEntry struct {
	signedIn bool // 页面里的 Lz8rbb 登录标志
	token    string
	pushID   string // 上传文件用的 Push-ID 头
	pctx     string // 上传文件用的 X-Client-Pctx 头
	fetched  time.Time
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

// fetchAppTokensFn 便于测试替换。
var fetchAppTokensFn = fetchAppTokens

var snlm0eRe = regexp.MustCompile(`"SNlM0e":"([^"]{10,200})"`)

var signedInRe = regexp.MustCompile(`"Lz8rbb"\s*:\s*(true|false)\s*[,}]`)

// 上传要的两个页面参数，跟 XSRF token 同页取，省一次页面请求。
var pushIDRe = regexp.MustCompile(`"qKIAYe":"([^"]{4,400})"`)

var pctxRe = regexp.MustCompile(`"Ylro7b":"([^"]{4,400})"`)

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
	for n := 0; n <= maxAuthUser; n++ {
		delete(xsrfCache, xsrfKey(cookie, n))
	}
	xsrfMu.Unlock()
}

var (
	errEmptyAccountCookie    = errors.New("account cookie is empty")
	errMissingAccountSAPISID = errors.New("processSession requires SAPISID in the account cookie")
)

// requireLegacyXSRF 检查某项旧接口能力所需的令牌；缺令牌不等于账号未登录。
func requireLegacyXSRF(token, feature string) error {
	if token == "" {
		return fmt.Errorf("%s不可用: %w", feature, errMissingXSRFToken)
	}
	return nil
}

// getGenerationXSRF 校验账号的页面登录态。旧传输额外要求 SNlM0e；processSession
// 使用 Cookie 和 SAPISIDHASH，可以不带旧 at 参数。
func getGenerationXSRF(cookie string, authuser int, proxyURL string, webChannel bool) (string, error) {
	if strings.TrimSpace(cookie) == "" {
		return "", errEmptyAccountCookie
	}
	if webChannel && extractSAPISID(cookie) == "" {
		return "", errMissingAccountSAPISID
	}
	e, err := getPageTokens(cookie, authuser, proxyURL)
	if err != nil {
		return "", err
	}
	if !webChannel && e.token == "" {
		return "", errMissingXSRFToken
	}
	return e.token, nil
}

// getXSRF 取该 cookie（第 authuser 个号）对应的 XSRF token；命中缓存且没过期就直接返回。
// cookie 为空（匿名）时返回空串——匿名请求不需要这个字段。
func getXSRF(cookie string, authuser int, proxyURL string) (string, error) {
	if cookie == "" {
		return "", nil
	}
	e, err := getPageTokens(cookie, authuser, proxyURL)
	if err != nil {
		return "", err
	}
	if e.token == "" {
		return "", errMissingXSRFToken
	}
	return e.token, nil
}

// getPageTokens 一起缓存登录态和可选令牌。已登录但没有 SNlM0e 的页面也能缓存，
// getXSRF 则仍须检查旧令牌是否存在。
func getPageTokens(cookie string, authuser int, proxyURL string) (xsrfEntry, error) {
	key := xsrfKey(cookie, authuser)

	xsrfMu.Lock()
	if e, ok := xsrfCache[key]; ok && time.Since(e.fetched) < xsrfTTL {
		if time.Since(e.fetched) >= xsrfRefreshAhead && !e.refreshing {
			e.refreshing = true
			xsrfCache[key] = e
			go refreshXSRF(key, cookie, authuser, proxyURL, e.fetched)
		}
		xsrfMu.Unlock()
		if cookie != "" && !e.signedIn {
			return xsrfEntry{}, errAccountSignedOut
		}
		return e, nil
	}
	xsrfMu.Unlock()
	return fetchAndCachePageTokens(cookie, authuser, proxyURL)
}

// fetchAndCachePageTokens 重抓并缓存页面，上传缺参数时也通过同一条路径校验登录态。
// 已有条目在等待期间失效或被替换时，丢弃这次抓取结果，避免旧响应回写登录态。
func fetchAndCachePageTokens(cookie string, authuser int, proxyURL string) (xsrfEntry, error) {
	key := xsrfKey(cookie, authuser)
	xsrfMu.Lock()
	previous, hadPrevious := xsrfCache[key]
	xsrfMu.Unlock()

	e, err := fetchAppTokensFn(cookie, authuser, proxyURL)
	xsrfMu.Lock()
	defer xsrfMu.Unlock()
	current, exists := xsrfCache[key]
	if exists != hadPrevious || (exists && !current.fetched.Equal(previous.fetched)) {
		if exists && time.Since(current.fetched) < xsrfTTL {
			if cookie != "" && !current.signedIn {
				return xsrfEntry{}, errAccountSignedOut
			}
			return current, nil
		}
		return xsrfEntry{}, errors.New("fetch /app: cached page changed during fetch")
	}
	if err != nil {
		if xsrfErrBlamesCookie(err) {
			delete(xsrfCache, key)
		}
		return xsrfEntry{}, err
	}
	xsrfCache[key] = e
	return e, nil
}

// refreshXSRF 提前刷新共享页面缓存。网络或解析失败时保留 TTL 内的旧条目；
// 明确登录失效时作废缓存。已被检测、轮转或其他请求更新的缓存不能被旧刷新覆盖。
func refreshXSRF(key, cookie string, authuser int, proxyURL string, fetched time.Time) {
	fresh, err := fetchAppTokensFn(cookie, authuser, proxyURL)
	xsrfMu.Lock()
	defer xsrfMu.Unlock()
	cur, ok := xsrfCache[key]
	if !ok || !cur.fetched.Equal(fetched) {
		return
	}
	if err != nil {
		if xsrfErrBlamesCookie(err) {
			delete(xsrfCache, key)
			logf("[xsrf] 后台提前刷新发现登录失效，已作废缓存: %v", err)
			return
		}
		cur.refreshing = false
		xsrfCache[key] = cur
		logf("[xsrf] 后台提前刷新失败，旧 token 继续用到过期: %v", err)
		return
	}
	xsrfCache[key] = fresh
}

// getUploadTokens 取上传要用的 Push-ID / X-Client-Pctx，不要求页面里有 SNlM0e。
// 与生成共享登录态缓存；缓存缺上传参数时重抓，不能只因旧令牌还在就直接返回。
func getUploadTokens(cookie string, authuser int, proxyURL string) (pushID, pctx string, err error) {
	key := xsrfKey(cookie, authuser)
	xsrfMu.Lock()
	cached, ok := xsrfCache[key]
	incomplete := ok && time.Since(cached.fetched) < xsrfTTL && cached.pushID == ""
	xsrfMu.Unlock()

	var e xsrfEntry
	if incomplete {
		e, err = fetchAndCachePageTokens(cookie, authuser, proxyURL)
	} else {
		e, err = getPageTokens(cookie, authuser, proxyURL)
	}
	if err != nil {
		return "", "", err
	}
	if e.pushID == "" {
		return "", "", fmt.Errorf("no Push-ID in page (cannot upload files)")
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
	pageURL := geminiBase(authuser) + "/app"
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

// fetchAppTokens 根据页面登录标志校验登录态，不依赖旧令牌。
func fetchAppTokens(cookie string, authuser int, proxyURL string) (xsrfEntry, error) {
	e, err := fetchPageTokens(cookie, authuser, proxyURL)
	if err != nil {
		return xsrfEntry{}, err
	}
	if cookie != "" && !e.signedIn {
		return xsrfEntry{}, errAccountSignedOut
	}
	return e, nil
}

// fetchPageTokens 分别读取 Lz8rbb、旧令牌和上传参数。
// 登录字段缺失或格式不合法时返回解析错误，不能据此判定未登录。
func fetchPageTokens(cookie string, authuser int, proxyURL string) (xsrfEntry, error) {
	body, err := fetchAppPage(cookie, authuser, proxyURL)
	if err != nil {
		return xsrfEntry{}, err
	}
	e := xsrfEntry{fetched: time.Now()}
	if m := signedInRe.FindSubmatch(body); m != nil {
		e.signedIn = string(m[1]) == "true"
	} else if cookie != "" {
		return xsrfEntry{}, errors.New("fetch /app: missing or invalid Lz8rbb login flag")
	}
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
type appPageStatusError struct {
	Status   int
	Location string // host+path，没有 Location 头时为空
	// MissingOSID：跳的是登录页，且 cookie 里没有 OSID。2026-11-21 实测去掉 OSID
	// 就 302 到 ServiceLogin?osid=1，带上就 200，所以这种组合直接点名缺 OSID。
	MissingOSID bool
}

// appPageError 在 newAppPageStatusError 之上补 MissingOSID 判断（要看 cookie）。
func appPageError(status int, location, cookie string) *appPageStatusError {
	e := newAppPageStatusError(status, location)
	e.MissingOSID = cookie != "" && strings.HasPrefix(e.Location, "accounts.google.com") &&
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
	return e
}

func (e *appPageStatusError) Error() string {
	if e.MissingOSID {
		return fmt.Sprintf("fetch /app: HTTP %d -> %s (cookie 缺 OSID)", e.Status, e.Location)
	}
	if e.Location != "" {
		return fmt.Sprintf("fetch /app: HTTP %d -> %s", e.Status, e.Location)
	}
	return fmt.Sprintf("fetch /app: HTTP %d", e.Status)
}
