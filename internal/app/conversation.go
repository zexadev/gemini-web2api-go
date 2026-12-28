package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"
	"github.com/google/uuid"
)

// convState 是一路 Gemini 原生会话的状态。整条会话绑定同一个 cookie / 出口，中途不换
// —— 换了 Gemini 就当成另一个会话，续接的 cid 失效。
type convState struct {
	cid, rid, rcid, tok26 string
	turn                  int    // 会话内轮次索引，填 inner[17]，逐轮 +1
	cookie                string // 会话绑定 cookie：登录号的 cookie，或匿名 /app 拿的 session
	sapisid               string // 登录态算 SAPISIDHASH 用；匿名为空
	isLogin               bool
	accountID             int64
	authuser              int // 登录号的账号序号（/u/N）；整条会话不变，匿名为 0
	proxyID               int64
	proxyURL              string
	updated               time.Time
}

const (
	// convTTL 跟导出 cookie ~2 小时寿命对齐，过期的会话状态没有复用价值。
	convTTL = 90 * time.Minute
	convMax = 4000
)

var (
	convMu    sync.Mutex
	convStore = map[string]*convState{}
)

// convTake atomically consumes the longest matching proper prefix. A state is
// never left under an old fingerprint after Google advances it: concurrent
// duplicates and forks start fresh instead of mutating the same upstream turn.
func convTake(keys []string) (*convState, int) {
	var expired []*convState
	defer func() { // 在解锁之后跑
		for _, st := range expired {
			convRetire(st, convExpiredWhy())
		}
	}()
	convMu.Lock()
	defer convMu.Unlock()
	for i := len(keys) - 2; i >= 0; i-- {
		st, ok := convStore[keys[i]]
		if !ok {
			continue
		}
		delete(convStore, keys[i])
		if time.Since(st.updated) > convTTL {
			expired = append(expired, st)
			continue
		}
		copy := *st
		return &copy, i + 1
	}
	return nil, 0
}

// convPut 存一路会话，超量就按最旧的淘汰一批。
func convPut(key string, st *convState) {
	if key == "" {
		return
	}
	var dropped []retiredConv
	defer func() { // 在解锁之后跑
		for i := range dropped {
			convRetire(&dropped[i].st, dropped[i].why)
		}
	}()
	convMu.Lock()
	defer convMu.Unlock()
	snapshot := *st
	snapshot.updated = time.Now()
	// 同一段历史另起了一路新会话、回答又一模一样（重新生成时旧头已被取走），键相同，旧的那路被顶掉。
	if old, ok := convStore[key]; ok && old.cid != snapshot.cid {
		dropped = append(dropped, retiredConv{*old, "被同一段历史的新会话顶掉"})
	}
	convStore[key] = &snapshot
	if len(convStore) > convMax {
		// 简单淘汰：删掉过期的；还超就删最旧的一小批。
		var oldestK string
		var oldestT time.Time
		first := true
		for k, v := range convStore {
			if time.Since(v.updated) > convTTL {
				delete(convStore, k)
				dropped = append(dropped, retiredConv{*v, convExpiredWhy()})
				continue
			}
			if first || v.updated.Before(oldestT) {
				oldestK, oldestT, first = k, v.updated, false
			}
		}
		if len(convStore) > convMax && oldestK != "" {
			dropped = append(dropped, retiredConv{*convStore[oldestK], fmt.Sprintf("会话数超过 %d，淘汰最旧的", convMax)})
			delete(convStore, oldestK)
		}
	}
}

// convSweep 清掉过期的会话状态。过期的本来也续接不上，以前要等 convTake 碰到它、或总数超
// convMax 才删；开着自动删会话时，网页上那条要等到这里才删得掉（#128）。调度器每分钟跑一次。
func convSweep() {
	var expired []*convState
	convMu.Lock()
	for k, v := range convStore {
		if time.Since(v.updated) > convTTL {
			delete(convStore, k)
			expired = append(expired, v)
		}
	}
	convMu.Unlock()
	for _, st := range expired {
		convRetire(st, convExpiredWhy())
	}
}

func convExpiredWhy() string {
	return fmt.Sprintf("空闲超过 %d 分钟", int(convTTL.Minutes()))
}

// retiredConv 是一路不会再续接的会话：过期了、被淘汰或被顶掉、续接失败。
type retiredConv struct {
	st  convState
	why string
}

var (
	convRetireCh   = make(chan retiredConv, 512)
	convRetireOnce sync.Once
	// convRetireGap：两次删除之间隔一会儿，一次扫出一批过期会话时别一下子全打出去。
	convRetireGap = time.Second
)

// convRetire：开了「自动删网页会话」时，把一路不再续接的多轮会话交给后台，删掉网页上那条（#128）。
// 多轮会话要靠服务端留着才能续接，出完结果不能像单轮那样马上删，只能等它不会再续接了再删。
// 只管池里的号、拿到过 cid 的：匿名会话没有 accountID、也不落账号，首轮就失败的没有 cid。
// 不阻塞，队列满了就不删、记日志。别在拿着 convMu 的时候调。
func convRetire(st *convState, why string) {
	if st == nil || st.cid == "" || st.accountID == 0 || !rtCfg().AutoDeleteConversation {
		return
	}
	convRetireOnce.Do(func() { go convRetireWorker() })
	select {
	case convRetireCh <- retiredConv{*st, why}:
	default:
		logf("[conv-autodel] 待删队列满了，会话 %s 留着", st.cid)
	}
}

func convRetireWorker() {
	for r := range convRetireCh {
		deleteRetiredConv(r.st, r.why)
		time.Sleep(convRetireGap)
	}
}

// deleteRetiredConv 用账号现在的 cookie 删：会话可能是一个多小时前建的，1PSIDTS 早就换过了。
// 号已经从池里删掉或停用了就不删。走账号绑定的出口、占一个出口名额，跟发对话一样。
func deleteRetiredConv(st convState, why string) {
	a := accountByID(st.accountID)
	if a == nil || a.Status != "enabled" {
		logf("[conv-autodel] 账号 #%d 不在池里或已停用，会话 %s 留着", st.accountID, st.cid)
		return
	}
	prefer := a.ProxyID
	if prefer == 0 {
		prefer = st.proxyID
	}
	p, ok, err := acquireSlot(prefer)
	if !ok {
		logf("[conv-autodel] 拿不到出口，会话 %s 留着：%v", st.cid, err)
		return
	}
	defer releaseSlot(p.ID)
	xsrf, err := getXSRF(a.Cookie, a.AuthUser, p.URL)
	if err != nil {
		logf("[conv-autodel] 账号 #%d 取不到 XSRF，会话 %s 留着：%v", a.ID, st.cid, err)
		return
	}
	logf("[conv-autodel] 账号 #%d 的多轮会话 %s %s，删掉", a.ID, st.cid, why)
	deleteConversation(st.cid, a.Cookie, extractSAPISID(a.Cookie), xsrf, p.URL, a.AuthUser)
}

// canonicalMessages retains the semantic message structure, including tools.
// JSON escaping makes embedded control characters unambiguous.
func canonicalMessages(messages []map[string]interface{}) string {
	b, _ := json.Marshal(normalizeConversationMessages(messages))
	return string(b)
}

func hashStr(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

var rcidRe = regexp.MustCompile(`"(rc_[A-Za-z0-9_-]{6,})"`)

// candidateID 取帧里的回复候选 id：inner[4][0][0]（rc_xxx）。
func candidateID(f []interface{}) string {
	if len(f) <= 4 {
		return ""
	}
	cands, ok := f[4].([]interface{})
	if !ok || len(cands) == 0 {
		return ""
	}
	first, ok := cands[0].([]interface{})
	if !ok || len(first) == 0 {
		return ""
	}
	if s, ok := first[0].(string); ok && strings.HasPrefix(s, "rc_") {
		return s
	}
	return ""
}

// parseConvIDs 从 StreamGenerate 响应里取续接要用的四样：cid=[1][0]、rid=[1][1]、
// tok26=帧[26]、rcid=帧[4][0][0] 的 rc_xxx（登录态续接第 3 位要用它，匿名为空）。
// rcid 要从解开的内层 JSON 里取：外层原始串里引号是转义的（\"rc_xxx\"），
// 正则 "(rc_…)" 匹配不上，正则只留作兜底。
func parseConvIDs(raw string) (cid, rid, rcid, tok26 string) {
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "[[") {
			continue
		}
		var arr []interface{}
		if json.Unmarshal([]byte(line), &arr) != nil {
			continue
		}
		for _, it := range arr {
			row, ok := it.([]interface{})
			if !ok || len(row) < 3 || row[0] != "wrb.fr" {
				continue
			}
			payload, ok := row[2].(string)
			if !ok {
				continue
			}
			var f []interface{}
			if json.Unmarshal([]byte(payload), &f) != nil {
				continue
			}
			if len(f) > 1 {
				if meta, ok := f[1].([]interface{}); ok && len(meta) >= 2 {
					if s, ok := meta[0].(string); ok && s != "" {
						cid = s
					}
					if s, ok := meta[1].(string); ok && s != "" {
						rid = s
					}
				}
			}
			if len(f) > 26 {
				if s, ok := f[26].(string); ok && s != "" {
					tok26 = s
				}
			}
			if s := candidateID(f); s != "" {
				rcid = s
			}
		}
	}
	if rcid == "" {
		if m := rcidRe.FindStringSubmatch(raw); m != nil {
			rcid = m[1]
		}
	}
	return
}

// getAnonSession 匿名 GET /app 拿一份 session cookie（NID/COMPASS 等），给匿名多轮当会话
// 载体。续接请求必须每轮带上它，否则被服务端当新会话（实测不带 0/4 通、带 4/4 通）。
// 必须走跟正式请求同一出口。
func getAnonSession(proxyURL string) (string, error) {
	req := func() (*http.Response, io.ReadCloser, []string, error) {
		if proxyURL != "" {
			r, err := http.NewRequest("GET", "https://gemini.google.com/app", nil)
			if err != nil {
				return nil, nil, nil, err
			}
			applyChromeHeaders(r)
			for k, v := range appPageHeaders() {
				r.Header.Set(k, v)
			}
			resp, err := getStdlibClient(proxyURL).Do(r)
			if err != nil {
				return nil, nil, nil, err
			}
			return resp, resp.Body, resp.Header.Values("Set-Cookie"), nil
		}
		r, err := fhttp.NewRequest("GET", "https://gemini.google.com/app", nil)
		if err != nil {
			return nil, nil, nil, err
		}
		applyBrowserFHeaders(r)
		for k, v := range appPageHeaders() {
			r.Header.Set(k, v)
		}
		resp, err := getTLSClient().Do(r)
		if err != nil {
			return nil, nil, nil, err
		}
		return nil, resp.Body, resp.Header.Values("Set-Cookie"), nil
	}
	_, body, setCookies, err := req()
	if err != nil {
		return "", err
	}
	if body != nil {
		io.Copy(io.Discard, body)
		body.Close()
	}
	var pairs []string
	seen := map[string]bool{}
	for _, sc := range setCookies {
		nv := strings.SplitN(sc, ";", 2)[0]
		name := strings.TrimSpace(strings.SplitN(nv, "=", 2)[0])
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		pairs = append(pairs, strings.TrimSpace(nv))
	}
	if len(pairs) == 0 {
		return "", fmt.Errorf("匿名 /app 没返回 Set-Cookie")
	}
	return strings.Join(pairs, "; "), nil
}

// convAccountUnusableError 是会话绑定的登录号取不到 XSRF：cookie 失效或被拦。
// 新会话据此换下一个号；续接的会话绑死在这个号上，只能报错。
type convAccountUnusableError struct {
	AccountID int64
	Err       error
}

func (e *convAccountUnusableError) Error() string { return "取 XSRF 失败: " + e.Err.Error() }
func (e *convAccountUnusableError) Unwrap() error { return e.Err }

// convXSRF 给登录态会话取 XSRF，失败时的处理跟单轮路径（gemini.go 挑号那段）一致：
// 先强制轮转一次再重取，救回来就把新 cookie 换进会话；救不回来且是 cookie 的错
// （xsrfErrBlamesCookie）就记一次失败。之前这里失败直接返回，不计数也不换号，
// 开着 multi_turn 时死号的 fail_count 永远是 0、一直显示健康，新会话每次轮到它都失败。
func convXSRF(conv *convState, proxyURL string) (string, error) {
	tok, err := getXSRF(conv.cookie, conv.authuser, proxyURL)
	if err == nil {
		return tok, nil
	}
	if acct := accountByID(conv.accountID); acct != nil {
		if _, _, rerr := rotateAccount(*acct); rerr == nil {
			if fresh := accountByID(conv.accountID); fresh != nil {
				if tok2, err2 := getXSRF(fresh.Cookie, fresh.AuthUser, proxyURL); err2 == nil {
					logf("[cookie] 账号 #%d 轮转后恢复可用", fresh.ID)
					conv.cookie = fresh.Cookie
					conv.sapisid = extractSAPISID(fresh.Cookie)
					return tok2, nil
				}
			}
		}
	}
	markXSRFFailure(conv.accountID, err)
	logf("[conv] 账号 #%d 不可用：%v", conv.accountID, err)
	return "", &convAccountUnusableError{AccountID: conv.accountID, Err: err}
}

// streamGenerateConv 发一路会话的一轮。turn==0 是首轮（建会话），>0 是续接（只发新消息）。
// 整条会话绑定 conv.cookie / conv.proxyID，中途不换号不换出口。成功后回填 conv 的
// cid/rid/rcid/tok26 和 turn+1，供下一轮续接。
func streamGenerateConv(prompt string, mc ModelConfig, conv *convState,
	onDelta, onReasoning func(string)) (*StreamResult, error) {
	p, slotOK, slotErr := acquireSlot(conv.proxyID)
	if !slotOK {
		// 带上会话的号：账号是 0 的失败记录在面板上显示成「匿名」（#138）
		return &StreamResult{AccountID: conv.accountID}, slotErr
	}
	defer releaseSlot(p.ID)
	proxyURL := p.URL
	pickedOK := p.ID > 0

	// 首轮定出口；续接沿用会话原出口（acquireSlot 已优先，但拿不到原出口时只能换，
	// 换了续接大概率失败，靠调用方回退到全量重发兜底）。
	if conv.turn == 0 {
		conv.proxyID = p.ID
		conv.proxyURL = proxyURL
		// 匿名首轮：没有登录 cookie，就地拿一份 session cookie 当会话载体。
		if conv.cookie == "" && !conv.isLogin {
			c, err := getAnonSession(proxyURL)
			if err != nil {
				return &StreamResult{ProxyID: p.ID, ProxyName: p.Name}, fmt.Errorf("建匿名会话失败: %w", err)
			}
			conv.cookie = c
		}
	}

	// 登录态每轮要带 at（XSRF）；匿名不要。
	xsrf := ""
	if conv.isLogin && conv.cookie != "" {
		tok, err := convXSRF(conv, proxyURL)
		if err != nil {
			if pickedOK && xsrfErrBlamesExit(err) {
				recordProxyResult(p.ID, false, err.Error())
			}
			return &StreamResult{ProxyID: p.ID, ProxyName: p.Name, AccountID: conv.accountID}, err
		}
		xsrf = tok
	}

	inner := make([]interface{}, innerSlots)
	inner[0] = []interface{}{prompt, 0, nil, nil, nil, nil, 0}
	inner[1] = []interface{}{"en"}
	if conv.turn == 0 {
		inner[2] = []interface{}{"", "", "", nil, nil, nil, nil, nil, nil, ""}
	} else {
		// 续接：[cid, rid, rcid(登录)/""(匿名), null×6, tok26]
		inner[2] = []interface{}{conv.cid, conv.rid, conv.rcid,
			nil, nil, nil, nil, nil, nil, conv.tok26}
	}
	inner[6] = []interface{}{0}
	inner[7] = 1
	inner[10] = 1
	inner[11] = 0
	inner[17] = []interface{}{[]interface{}{conv.turn}}
	inner[18] = 0
	inner[27] = 1
	inner[30] = []interface{}{4}
	inner[41] = []interface{}{1}
	inner[53] = 0
	reqUUID := uuid.NewString()
	inner[59] = reqUUID
	inner[61] = []interface{}{}
	inner[68] = 1
	mode := mc.wireMode(conv.isLogin) // 匿名续接也带 /app 拿的 session cookie，不能拿 cookie 非空判登录
	inner[79] = mode
	tw := mc.thinkWire()
	inner[80] = tw
	inner[91] = 0
	inner[96] = 0
	if tw != thinkingNormal {
		inner[96] = 1
	}
	tier := 0
	if conv.isLogin {
		tier = accountTier(conv.cookie, conv.sapisid, xsrf, proxyURL, conv.authuser)
		noteAccountTier(conv.accountID, tier)
	}
	// 多轮不转附件。免费号 / 匿名超过上下文上限就报错；付费号只受正文硬上限管，callGeminiConv 判过了。
	if e := freeContextError(prompt, conv.isLogin, tier); e != nil {
		return &StreamResult{ProxyID: p.ID, ProxyName: p.Name, AccountID: conv.accountID}, e
	}
	applyNoHangSlots(inner, mc.Mode, conv.isLogin, tier, tw)

	innerJSON, _ := json.Marshal(inner)
	outerJSON, _ := json.Marshal([]interface{}{nil, string(innerJSON)})

	buildBody := func(at string) string {
		form := url.Values{}
		form.Set("f.req", string(outerJSON))
		if at != "" {
			form.Set("at", at)
		}
		return form.Encode()
	}
	body := buildBody(xsrf)

	geminiHeaders := buildGeminiHeaders(conv.cookie, conv.sapisid, mc.HexID)
	setAuthUserHeaders(geminiHeaders, conv.authuser)
	geminiHeaders["x-goog-ext-525001261-jspb"] = buildModelHeader(mc.HexID, mode, mc.thinkWire(), uuid.NewString())
	geminiHeaders["x-goog-ext-525005358-jspb"] = fmt.Sprintf(`["%s",1]`, reqUUID)

	reqid := time.Now().UnixNano() % 1000000
	endpoint := fmt.Sprintf(
		"%s/_/BardChatUi/data/assistant.lamda.BardFrontendService/StreamGenerate?bl=%s&hl=en&_reqid=%d&rt=c",
		geminiBase(conv.authuser), currentBL(proxyURL), reqid)

	tracker := &deltaTracker{}
	rtracker := &deltaTracker{}
	strictCheck := strictLineCheck(mc, func() int64 { return conv.accountID })
	var lineCB func(string) error
	if onDelta != nil || onReasoning != nil || strictCheck != nil {
		lineCB = func(line string) error {
			if strictCheck != nil {
				if err := strictCheck(line); err != nil {
					return err
				}
			}
			// 出错话术在吐给客户端之前拦下，中断读取走重试（见 gemini.go 同一处）。
			if failureReplyInLine(line) {
				return errUpstreamFailureReply
			}
			if onReasoning != nil {
				if r := reasoningInLine(line); r != "" {
					if d := rtracker.Push(r); d != "" {
						onReasoning(d)
					}
				}
			}
			if onDelta == nil {
				return nil
			}
			for _, t := range renderedTextsInLine(line, false) {
				if d := tracker.Push(t); d != "" {
					onDelta(d)
				}
			}
			return nil
		}
	}

	t0 := time.Now()
	var lastErr error
	xsrfRetried := false
	blRetried := false
	for attempt := 0; attempt < rtCfg().RetryAttempts; attempt++ {
		statusCode, raw, ttfb, setCookie, err := doGeminiRequest(endpoint, body, geminiHeaders, proxyURL, lineCB)
		if len(setCookie) > 0 && conv.cookie != "" {
			if merged := mergeSetCookie(conv.cookie, setCookie); merged != conv.cookie {
				conv.cookie = merged
				updateAccountCookie(conv.accountID, merged)
			}
		}
		// 降级：同一个号重试还是降级，直接交给上层（见 gemini.go 同一处）。
		var mde *ModelDowngradedError
		if errors.As(err, &mde) {
			return &StreamResult{ProxyID: p.ID, ProxyName: p.Name, AccountID: conv.accountID,
				UpstreamModel: mde.Reported, TotalMs: time.Since(t0).Milliseconds(),
				Emitted: tracker.emitted, EmittedReasoning: rtracker.emitted}, err
		}
		if err == nil && statusCode == 400 && isXSRFError(string(raw)) && conv.cookie != "" && !xsrfRetried && tracker.emitted == "" && rtracker.emitted == "" {
			xsrfRetried = true
			invalidateXSRF(conv.cookie)
			if tok, xerr := getXSRF(conv.cookie, conv.authuser, proxyURL); xerr == nil && tok != "" {
				xsrf = tok
				body = buildBody(xsrf)
				attempt--
				continue
			}
		}
		if err == nil && (statusCode == 405 || statusCode == 400) && !blRetried && rtCfg().GeminiBLAuto && tracker.emitted == "" && rtracker.emitted == "" {
			blRetried = true
			oldBL := currentBL(proxyURL)
			refreshBL(proxyURL)
			if newBL := currentBL(proxyURL); newBL != "" && newBL != oldBL {
				endpoint = fmt.Sprintf(
					"%s/_/BardChatUi/data/assistant.lamda.BardFrontendService/StreamGenerate?bl=%s&hl=en&_reqid=%d&rt=c",
					geminiBase(conv.authuser), newBL, reqid)
				attempt--
				continue
			}
		}
		if err == nil && statusCode == 200 && upstreamRejectedTooLarge(string(raw), len(prompt)) {
			logf("[conv] 上游嫌请求太大直接拒了（正文 %d 字节），不重试", len(prompt))
			lastErr = &PromptTooLongError{Bytes: len(prompt), HasCookie: conv.isLogin, Kind: limitUpstreamRejected}
			break
		}
		if err != nil || statusCode != 200 || !hasContentFrame(string(raw)) {
			if err == nil && statusCode == 200 {
				lastErr = fmt.Errorf("续接无内容帧（会话可能已失效，raw %d 字节）", len(raw))
			} else if err != nil {
				lastErr = err
			} else {
				lastErr = fmt.Errorf("upstream HTTP %d: %s", statusCode, truncate(string(raw), 160))
			}
			// 出错话术和流式空闲超时跟出口无关，不记进代理健康度
			if pickedOK && !errors.Is(err, errUpstreamFailureReply) && !errors.Is(err, errIdleTimeout) {
				recordProxyResult(p.ID, false, lastErr.Error())
			}
			if tracker.emitted != "" || rtracker.emitted != "" {
				break
			}
			if !retryAfterTimeout(err) {
				logf("上游超时，retry_on_timeout 关着，不再重试: %v", err)
				break
			}
			if attempt < rtCfg().RetryAttempts-1 {
				if errors.Is(err, errUpstreamFailureReply) {
					logf("retry %d/%d: %v", attempt+1, rtCfg().RetryAttempts, err)
				}
				time.Sleep(time.Duration(rtCfg().RetryDelaySec) * time.Second)
			}
			continue
		}
		// 非流式没有 lineCB，在这里补判出错话术。续接状态还没回填，重发仍接在上一轮后面。
		if hasFailureReply(string(raw)) {
			lastErr = errUpstreamFailureReply
			if tracker.emitted != "" || rtracker.emitted != "" {
				break
			}
			if attempt < rtCfg().RetryAttempts-1 {
				logf("retry %d/%d: %v", attempt+1, rtCfg().RetryAttempts, lastErr)
				time.Sleep(time.Duration(rtCfg().RetryDelaySec) * time.Second)
			}
			continue
		}
		// 成功：回填续接状态。
		cid, rid, rcid, tok26 := parseConvIDs(string(raw))
		if cid != "" {
			conv.cid = cid
		}
		if rid != "" {
			conv.rid = rid
		}
		if rcid != "" {
			conv.rcid = rcid
		}
		conv.tok26 = tok26 // 每轮更新（可能为空）
		conv.turn++
		if pickedOK {
			recordProxyResult(p.ID, true, "")
		}
		markCookieByStatus(conv.accountID, 200, "")
		result := &StreamResult{
			Emitted:          tracker.emitted,
			EmittedReasoning: rtracker.emitted,
			Raw:              string(raw),
			Reasoning:        extractReasoning(string(raw)),
			UpstreamModel:    extractUpstreamModel(string(raw)),
			ProxyID:          p.ID,
			ProxyName:        p.Name,
			AccountID:        conv.accountID,
			TTFBMs:           ttfb,
			TotalMs:          time.Since(t0).Milliseconds(),
		}
		fetchUnrequestedMedia(mc, result, conv.cookie, conv.sapisid, xsrf, proxyURL, conv.authuser)
		return result, nil
	}
	return &StreamResult{ProxyID: p.ID, ProxyName: p.Name, AccountID: conv.accountID}, lastErr
}

// callGeminiConv 是多轮开启时的入口：按历史前缀识别续接。
//   - 命中已知历史前缀 → 发全部新增消息（user 或 tool 结果），历史留服务端。
//   - 没命中 → 新建会话，首轮发全量拼接的历史（含 tools 指令，把当前上下文交给服务端）。
//
// 支持 tools（续接里也解析 ```tool_call``` 围栏）；图片走原单轮路径（callGemini）。
func callGeminiConv(messages []map[string]interface{}, mc ModelConfig,
	tools []map[string]interface{}, toolChoice interface{},
	onDelta, onReasoning func(string), options ...conversationOptions) (string, []ToolCall, *StreamResult, error) {
	messages = normalizeConversationMessages(messages)
	var opt conversationOptions
	if len(options) > 0 {
		opt = options[0]
	}
	scope := convScopeKey(mc, tools, toolChoice, opt.requestScope)
	conv, prefixLen := convTake(convPrefixKeys(messages, scope, opt.normalizeToolIDs))
	fresh := conv == nil

	var prompt string
	if fresh {
		// 首轮带上 tools 指令：模型要靠它知道怎么吐 tool_call 围栏，续接轮不再重发
		//（指令已在服务端首轮历史里）。
		prompt, _ = messagesToPrompt(messages, tools, toolChoice)
		logf("[conv] 新会话，首轮发 %d 字节（tools=%d）", len(prompt), len(tools))
	} else {
		prompt = buildPrompt(messages[prefixLen:], nil, nil)
		logf("[conv] 续接命中 turn=%d，只发 %d 字节（新增 %d 条消息，历史留服务端）", conv.turn, len(prompt), len(messages)-prefixLen)
	}
	// 多轮首轮正文超过内联上限时，若有登录号则回退单轮路径以启用上下文附件上传（兼容大上下文 coding agent）。
	if len(prompt) > promptInlineMaxBytes {
		if fresh && hasCookie() {
			logf("[conv] 首轮正文 %d 字节超过内联上限，回退单轮路径以启用上下文附件上传", len(prompt))
			return callGemini(prompt, latestUserMessage(messages), mc, tools, nil, onDelta, onReasoning)
		}
		return "", nil, &StreamResult{}, &PromptTooLongError{
			Kind: limitInlineMax, Bytes: len(prompt), Budget: promptInlineMaxBytes, HasCookie: hasCookie()}
	}

	// strict_model 换号只对新会话做：续接的会话绑死在原来的号上，降级了只记冷却、
	// 报错作废这路会话，客户端重试时当新会话全量重发，自然挑到别的号。
	exclude := map[int64]bool{}
	var res *StreamResult
	var err error
	for try := 0; try < maxCookieTries; try++ {
		if fresh {
			conv = &convState{}
			// 有 cookie 池就用登录号（能力更全），否则匿名（首轮就地拿 session cookie）。
			// #20 匿名优先：模型不需要登录态时不占号（多轮已被 gate 限成无图无工具，附件
			// 恒无，所以第二个参数传 false）。必须在调用前短路：挑号会更新
			// last_used_at，调了不用等于白占一轮。
			if !anonFirstEligible(mc, false) || tokensExceed(prompt, freeContextTokens) {
				a, _, perr := pickAccountForModel(mc, skipFreeAccountsFor(prompt, exclude))
				if perr != nil {
					// 换号时已经没号可挑：上一个号是取不到 XSRF，就报它，别说成降级
					var unusable *convAccountUnusableError
					if try > 0 && errors.As(err, &unusable) {
						break
					}
					// 上一个号是免费号、正文超了它的上限：报这个超长
					var ptl *PromptTooLongError
					if try > 0 && errors.As(err, &ptl) {
						break
					}
					var last *ModelDowngradedError
					if try > 0 && errors.As(err, &last) {
						// 换号时已经没号可挑：报上一个号真实的降级，补上解冻时间
						last.RetryAfter = perr.(*ModelDowngradedError).RetryAfter
						break
					}
					return "", nil, &StreamResult{}, perr
				}
				if a != nil {
					conv.cookie = a.Cookie
					conv.sapisid = extractSAPISID(a.Cookie)
					conv.isLogin = true
					conv.accountID = a.ID
					conv.authuser = a.AuthUser
					conv.proxyID = a.ProxyID
				}
			}
		}
		res, err = runConversationTurn(prompt, mc, conv, onDelta, onReasoning)
		// 新会话的号取不到 XSRF（convXSRF 里已记过失败）：排除它，换下一个号。
		var unusable *convAccountUnusableError
		if fresh && errors.As(err, &unusable) && unusable.AccountID > 0 {
			exclude[unusable.AccountID] = true
			continue
		}
		if !retryOnAnotherAccount(res, err, mc, exclude) || !fresh {
			break
		}
	}
	if err != nil {
		// The old head was consumed before generation; an ambiguous failure must
		// not restore it because the upstream may already have advanced.
		// 客户端重试会另起新会话，这一路就废了。首轮失败的没有 cid，convRetire 不管。
		convRetire(conv, "续接失败")
		return "", nil, res, err
	}
	text := extractResponseText(res.Raw)
	var toolCalls []ToolCall
	var dropped string
	if len(tools) > 0 {
		text, toolCalls, dropped = parseToolCallsDiag(text)
	}
	// 文本模型被上游切去生图 / 音乐（#105）：产物附在正文后面，续接历史也按这份正文记。
	if len(res.Artifacts) > 0 {
		text = appendArtifactMarkdown(text, res.Artifacts)
	}
	if text == "" && len(toolCalls) == 0 && dropped != "" {
		logf("[conv] unparseable tool_call (%s); retrying once on same conversation", dropped)
		repairPrompt := fmt.Sprintf(
			"Your previous ```tool_call``` block was not valid JSON (%s). "+
				"Output ONLY a single valid ```tool_call``` JSON block with properly escaped strings, and no other text.",
			dropped,
		)
		if retryRes, retryErr := runConversationTurn(repairPrompt, mc, conv, nil, nil); retryErr == nil {
			retryText := extractResponseText(retryRes.Raw)
			retryText, retryCalls, retryDropped := parseToolCallsDiag(retryText)
			if len(retryRes.Artifacts) > 0 {
				retryText = appendArtifactMarkdown(retryText, retryRes.Artifacts)
			}
			if retryText != "" || len(retryCalls) > 0 {
				if res.EmittedReasoning != "" {
					retryRes.Reasoning = res.Reasoning
					retryRes.EmittedReasoning = res.EmittedReasoning
				}
				retryRes.TotalMs += res.TotalMs
				text, toolCalls, dropped, res = retryText, retryCalls, retryDropped, retryRes
			} else if retryDropped != "" {
				dropped = retryDropped
				res = retryRes
			}
		} else {
			logf("[conv] 让模型重写 tool_call 的那一轮没成：%v", retryErr)
		}
	}
	if text == "" && len(toolCalls) == 0 && dropped != "" {
		convRetire(conv, "回复里只有解析不了的 tool_call")
		return "", nil, res, fmt.Errorf("upstream reply had only an unparseable tool_call block (%s; raw %d bytes)", dropped, len(res.Raw))
	}
	if text == "" && len(toolCalls) == 0 {
		convRetire(conv, "回复没有内容")
		return "", nil, res, fmt.Errorf("upstream returned no content frame (raw %d bytes)", len(res.Raw))
	}
	// Save the exact logical assistant turn, including tool calls. Only the new
	// head is published; tool-only replies must remain distinguishable.
	keys := convPrefixKeys(conversationMessagesWithReply(messages, text, toolCalls), scope, opt.normalizeToolIDs)
	if len(keys) > 0 {
		convPut(keys[len(keys)-1], conv)
	}
	return text, toolCalls, res, nil
}

// runConversationTurn is the upstream seam used by continuation regression tests.
var runConversationTurn = streamGenerateConv
