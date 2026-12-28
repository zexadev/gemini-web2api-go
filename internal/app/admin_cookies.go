package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// keyCookieWants 是判断一条 cookie 是否"复制全了"要看的关键项。
//
// 抓包实测浏览器每次发往 gemini.google.com 的有 30 个 cookie，其中 16 个是
// 每请求必带的登录态项。这里只挑最能反映"复制全没全"的几个来展示，不是说
// 别的不重要 —— 我们把整串原样转发，少一个就是少发一个。
var keyCookieWants = []string{"SID", "HSID", "SSID", "APISID", "SAPISID",
	"__Secure-1PSID", "__Secure-1PSIDTS", "__Secure-1PAPISID", "__Secure-1PSIDCC", "OSID"}

// cookieAcctView 是账号的脱敏视图：**不含完整 cookie 值**，只回状态摘要。
// 凭证没必要从服务端再发回浏览器一次（跟旧 handleAdminCookie 同原则）。
func cookieAcctView(a CookieAccount) map[string]interface{} {
	names := cookieNames(a.Cookie)
	nameSet := map[string]bool{}
	for _, n := range names {
		nameSet[n] = true
	}
	var key []string
	for _, w := range keyCookieWants {
		if nameSet[w] {
			key = append(key, w)
		}
	}
	tail := ""
	if s := extractSAPISID(a.Cookie); len(s) >= 4 {
		tail = s[len(s)-4:]
	}
	// health 是给面板标红用的派生健康度（#18）。判据用 fail_count：markAccountResult
	// 成功会把它清零、失败才 +1，而且只有 401/403 才算失败（见 markCookieByStatus），
	// 所以 fail_count>0 就是「当前鉴权在失败」= 多半 cookie 过期了，直接标红提示重导。
	//   dead     鉴权失败中（红）—— 不管启用还是被自动停用，只要 fail_count>0
	//   disabled 用户手动停用且没有失败记录（灰）
	//   unknown  还没成功用过/检测过（待检测）
	//   ok       在用、没失败（绿）
	health := "ok"
	switch {
	case a.FailCount > 0:
		health = "dead"
	case a.Status != "enabled":
		health = "disabled"
	case a.LastOkAt == 0:
		health = "unknown"
	}
	blockEntry, isBlocked := accountBlockInfo(a.ID)
	cooling := accountCoolingModels(a.ID)
	state := accountStateSummary(a, isBlocked, cooling)
	blockReason := ""
	var blockUntil int64
	if isBlocked {
		blockReason = blockEntry.Reason
		blockUntil = blockEntry.Until.Unix()
	}
	return map[string]interface{}{
		"id":             a.ID,
		"label":          a.Label,
		"status":         a.Status,
		"health":         health,
		"state":          state,
		"block_reason":   blockReason,
		"block_until":    blockUntil,
		"cooling_models": cooling,
		"note":           a.Note,
		"created_at":   a.CreatedAt,
		"last_used_at": a.LastUsedAt,
		"last_ok_at":   a.LastOkAt,
		"last_error":   a.LastError,
		"fail_count":   a.FailCount,
		"cookie_count": len(names),
		"key_cookies":  key,
		"sapisid_tail": tail,
		"has_1psidts":  nameSet["__Secure-1PSIDTS"],
		"has_osid":     nameSet["OSID"],
		"proxy_id":     a.ProxyID,
		"proxy_name":   proxyNameByID(a.ProxyID),
		"authuser":     a.AuthUser,
	}
}

// handleAdminCookies — GET 列出池 / POST 新增一条。
func handleAdminCookies(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		accts := accountList()
		items := make([]map[string]interface{}, 0, len(accts))
		for _, a := range accts {
			items = append(items, cookieAcctView(a))
		}
		total, enabled := accountCount()
		writeJSON(w, 200, map[string]interface{}{
			"items": items, "total": total, "enabled": enabled,
		})
	case http.MethodPost:
		var p struct {
			Label  string `json:"label"`
			Cookie string `json:"cookie"`
			Note   string `json:"note"`
			// 浏览器多号登录时的账号序号（/u/N），不传 = 0
			AuthUser int `json:"authuser"`
		}
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &p); err != nil {
			writeJSON(w, 400, map[string]string{"error": "bad json"})
			return
		}
		// 先校验再插，免得插进去一条序号不合法的半成品
		if p.AuthUser < 0 || p.AuthUser > maxAuthUser {
			writeJSON(w, 400, map[string]string{"error": fmt.Sprintf("账号序号要在 0..%d 之间", maxAuthUser)})
			return
		}
		id, err := accountAdd(p.Label, p.Cookie, p.Note)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		if p.AuthUser != 0 {
			if err := accountSetAuthUser(id, p.AuthUser); err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
		}
		logf("[cookies] 新增账号 #%d label=%q authuser=%d", id, strings.TrimSpace(p.Label), p.AuthUser)
		writeJSON(w, 200, map[string]interface{}{"id": id})
	default:
		writeJSON(w, 405, map[string]string{"error": "method not allowed"})
	}
}

// handleAdminCookieItem — /admin/api/cookies/{id}[/toggle]
//
//	DELETE          删除
//	POST .../toggle 翻转 enabled/disabled
//	PATCH           改 label / note / status
func handleAdminCookieItem(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/admin/api/cookies/")
	parts := strings.Split(rest, "/")
	if len(parts) < 1 || parts[0] == "" {
		writeJSON(w, 404, map[string]string{"error": "missing id"})
		return
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": "bad id"})
		return
	}
	action := ""
	if len(parts) > 1 {
		action = parts[1]
	}

	switch r.Method {
	case http.MethodDelete:
		if err := accountDelete(id); err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		logf("[cookies] 删除账号 #%d", id)
		writeJSON(w, 200, map[string]bool{"ok": true})
	case http.MethodPost:
		if action == "rotate" {
			for _, a := range accountList() {
				if a.ID == id {
					iv, names, err := rotateAccount(a)
					if err != nil {
						writeJSON(w, 200, map[string]interface{}{"ok": false, "detail": err.Error()})
						return
					}
					detail := "保活成功"
					if len(names) > 0 {
						detail = "保活成功，刷新了 " + strings.Join(names, ", ")
					}
					writeJSON(w, 200, map[string]interface{}{
						"ok": true, "detail": detail, "refreshed": names, "next_sec": int(iv.Seconds())})
					return
				}
			}
			writeJSON(w, 404, map[string]string{"error": "account not found"})
			return
		}
		if action == "check" {
			for _, a := range accountList() {
				if a.ID == id {
					writeJSON(w, 200, checkAccountCookie(a))
					return
				}
			}
			writeJSON(w, 404, map[string]string{"error": "account not found"})
			return
		}
		if action != "toggle" {
			writeJSON(w, 400, map[string]string{"error": "unknown action"})
			return
		}
		cur := ""
		for _, a := range accountList() {
			if a.ID == id {
				cur = a.Status
				break
			}
		}
		next := "enabled"
		if cur == "enabled" {
			next = "disabled"
		}
		if err := accountSetStatus(id, next); err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]interface{}{"status": next})
	case http.MethodPatch:
		var p struct {
			Label    *string `json:"label"`
			Note     *string `json:"note"`
			Status   *string `json:"status"`
			AuthUser *int    `json:"authuser"`
			// ProxyID 手动指定绑定的出口（#80），0 = 清掉绑定，下次用到哪个出口再自动绑。
			ProxyID *int64 `json:"proxy_id"`
		}
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &p); err != nil {
			writeJSON(w, 400, map[string]string{"error": "bad json"})
			return
		}
		if p.ProxyID != nil {
			if *p.ProxyID < 0 || (*p.ProxyID > 0 && !proxyExists(*p.ProxyID)) {
				writeJSON(w, 400, map[string]string{"error": "proxy not found"})
				return
			}
			bindAccountProxy(id, *p.ProxyID)
		}
		if p.AuthUser != nil {
			if err := accountSetAuthUser(id, *p.AuthUser); err != nil {
				writeJSON(w, 400, map[string]string{"error": err.Error()})
				return
			}
		}
		if p.Status != nil {
			if err := accountSetStatus(id, *p.Status); err != nil {
				writeJSON(w, 400, map[string]string{"error": err.Error()})
				return
			}
		}
		if p.Label != nil || p.Note != nil {
			// 只改传了的字段：没传的沿用当前值。
			var curLabel, curNote string
			for _, a := range accountList() {
				if a.ID == id {
					curLabel, curNote = a.Label, a.Note
					break
				}
			}
			if p.Label != nil {
				curLabel = *p.Label
			}
			if p.Note != nil {
				curNote = *p.Note
			}
			if err := accountUpdateMeta(id, curLabel, curNote); err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	default:
		writeJSON(w, 405, map[string]string{"error": "method not allowed"})
	}
}

// handleAdminCookieSync — POST /admin/api/cookies/sync，给浏览器扩展定时推 cookie。
//
// body: {"label":"me@gmail.com","authuser":0,"cookie":<串或扩展导出的 JSON 数组>}
// cookie 字段可以是字符串，也可以直接是 JSON 数组/对象（扩展里省得再 stringify 一层）。
// 鉴权跟其它 admin 接口一样，扩展用 Authorization: Bearer <admin_token>。
func handleAdminCookieSync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, 405, map[string]string{"error": "method not allowed"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": "bad body"})
		return
	}
	var p struct {
		Label    string          `json:"label"`
		AuthUser int             `json:"authuser"`
		Cookie   json.RawMessage `json:"cookie"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		writeJSON(w, 400, map[string]string{"error": "bad json"})
		return
	}
	cookie := strings.TrimSpace(string(p.Cookie))
	var s string
	if json.Unmarshal(p.Cookie, &s) == nil {
		cookie = s
	}
	if cookie == "" || cookie == "null" {
		writeJSON(w, 400, map[string]string{"error": "cookie 不能为空"})
		return
	}
	res, err := accountSync(p.Label, p.AuthUser, cookie)
	if err != nil {
		writeJSON(w, 400, map[string]interface{}{"success": false, "error": err.Error()})
		return
	}
	msg := map[string]string{
		"added":     "已新建账号 #%d",
		"updated":   "已更新账号 #%d",
		"unchanged": "账号 #%d 的 cookie 没有变化",
	}[res.Action]
	if res.Action != "unchanged" {
		logf("[cookies] 扩展同步：账号 #%d %s label=%q authuser=%d", res.ID, res.Action, strings.TrimSpace(p.Label), p.AuthUser)
	}
	writeJSON(w, 200, map[string]interface{}{
		"success": true, "id": res.ID, "action": res.Action,
		"message": fmt.Sprintf(msg, res.ID),
	})
}

// checkAllWorkers 是一键检测同时跑的号数。每个号只抓一次 /app；同一个出口的并发
// 仍受 per_ip_concurrent 限制（满了 acquireCheckSlot 会等），这里只是不让上百个号
// 一下全挤在等槽位上。
const checkAllWorkers = 8

// checkAllAccounts 对池里每个带 cookie 的号跑一次 checkAccountCookie，启用的、停用的
// 都查（停用的号也要能看出是不是真死了）。结果按账号列表的顺序返回。
func checkAllAccounts() []CookieCheck {
	var accts []CookieAccount
	for _, a := range accountList() {
		if strings.TrimSpace(a.Cookie) != "" {
			accts = append(accts, a)
		}
	}
	out := make([]CookieCheck, len(accts))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < checkAllWorkers && w < len(accts); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				a := accts[i]
				c := checkAccountCookie(a)
				c.ID, c.Label = a.ID, accountDisplayName(&a)
				out[i] = c
			}
		}()
	}
	for i := range accts {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	return out
}

// handleAdminCookieCheckAll 是面板的「一键检测」（#147）：POST，同步跑完再返回。
func handleAdminCookieCheckAll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, 405, map[string]string{"error": "method not allowed"})
		return
	}
	results := checkAllAccounts()
	valid, dead := 0, 0
	for _, c := range results {
		switch {
		case c.OK:
			valid++
		case c.Dead:
			dead++
		}
	}
	logf("[cookies] 一键检测 %d 个号：有效 %d / 失效 %d / 检测不了 %d", len(results), valid, dead, len(results)-valid-dead)
	writeJSON(w, 200, map[string]interface{}{
		"results": results, "valid": valid, "dead": dead, "unknown": len(results) - valid - dead,
	})
}

// handleAdminCookieDead 是面板的「删除已失效」（#147）。
//
//	GET  列出候选（见 deadAccountCandidates），面板拿去让用户确认
//	POST {"ids":[...]} 删除确认过的号：只删此刻仍是候选的，别的跳过。确认弹窗开着的
//	     时候号可能刚恢复，或者有新号被停用，所以不能「把当前候选全删」。
func handleAdminCookieDead(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		items := deadAccountCandidates()
		if items == nil {
			items = []deadCandidate{}
		}
		writeJSON(w, 200, map[string]interface{}{"items": items})
	case http.MethodPost:
		var req struct {
			IDs []int64 `json:"ids"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeJSON(w, 400, map[string]string{"error": "bad json: " + err.Error()})
			return
		}
		eligible := map[int64]bool{}
		for _, c := range deadAccountCandidates() {
			eligible[c.ID] = true
		}
		deleted, skipped := []int64{}, []int64{}
		for _, id := range req.IDs {
			if !eligible[id] {
				skipped = append(skipped, id)
				continue
			}
			if err := accountDelete(id); err != nil {
				writeJSON(w, 500, map[string]interface{}{"error": err.Error(), "deleted": deleted})
				return
			}
			clearCheckDead(id)
			delete(eligible, id)
			deleted = append(deleted, id)
		}
		logf("[cookies] 删除已失效：删了 %v，跳过 %v", deleted, skipped)
		writeJSON(w, 200, map[string]interface{}{"deleted": deleted, "skipped": skipped})
	default:
		writeJSON(w, 405, map[string]string{"error": "method not allowed"})
	}
}
