package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// CookieAccount 是 cookie 池里的一行：一个 Google 登录态账号。
type CookieAccount struct {
	ID         int64  `json:"id"`
	Label      string `json:"label"`
	Cookie     string `json:"cookie"` // 完整串，API 层按需脱敏后再返回
	Status     string `json:"status"`
	Note       string `json:"note"`
	CreatedAt  int64  `json:"created_at"`
	LastUsedAt int64  `json:"last_used_at"`
	LastOkAt   int64  `json:"last_ok_at"`
	LastError  string `json:"last_error"`
	FailCount  int64  `json:"fail_count"`
	ProxyID    int64  `json:"proxy_id"` // 绑定的出口，0 = 还没绑
	// AuthUser 是浏览器里多号登录时的账号序号：同一串 cookie 里登着好几个号，
	// 请求路径带 /u/N 才落到第 N 个号，0 = 默认号（裸路径）。
	AuthUser int `json:"authuser"`
}

// splitCookiePairs 把 "k=v; k=v" 拆成键值对。
//
// 按 ";" 切再逐段 TrimSpace，不按 "; " 切：从 DevTools 复制出来的串不一定带空格，
// 而按 "; " 切的话 "SID=a;SAPISID=b" 会整段当成一个键 —— 于是 extractSAPISID
// 取不到值、不发 Authorization 头、请求被上游当匿名处理，用户毫不知情。
//
// 值里可能含 "="（base64 补位），所以只在第一个等号处切。
func splitCookiePairs(cookie string) [][2]string {
	var out [][2]string
	for _, p := range strings.Split(cookie, ";") {
		p = strings.TrimSpace(p)
		if i := strings.Index(p, "="); i > 0 {
			out = append(out, [2]string{p[:i], p[i+1:]})
		}
	}
	return out
}

// cookieValue 从一整串 cookie 里取指定名字的值，取不到返回空串。
func cookieValue(cookie, name string) string {
	for _, kv := range splitCookiePairs(cookie) {
		if kv[0] == name {
			return kv[1]
		}
	}
	return ""
}

// extractSAPISID 从一整串 cookie 里取 SAPISID 的值，取不到返回空串。
func extractSAPISID(cookie string) string {
	return cookieValue(cookie, "SAPISID")
}

// cookieSubset 只留下指定名字的项，顺序跟原串一致。刷新 1PSIDTS 时不能把整串
// 都带上：多带 Chrome DBSC / 其它主机的 cookie 实测会让 RotateCookies 回 401。
func cookieSubset(cookie string, names []string) string {
	want := make(map[string]bool, len(names))
	for _, n := range names {
		want[n] = true
	}
	var parts []string
	seen := map[string]bool{}
	for _, kv := range splitCookiePairs(cookie) {
		if !want[kv[0]] || kv[1] == "" || seen[kv[0]] {
			continue
		}
		seen[kv[0]] = true
		parts = append(parts, kv[0]+"="+kv[1])
	}
	return strings.Join(parts, "; ")
}

// cookieNames 返回 cookie 串里出现的所有 cookie 名（顺序保留），供 UI 展示。
func cookieNames(cookie string) []string {
	var names []string
	for _, kv := range splitCookiePairs(cookie) {
		names = append(names, kv[0])
	}
	return names
}

func hasCookieName(cookie, name string) bool {
	for _, n := range cookieNames(cookie) {
		if n == name {
			return true
		}
	}
	return false
}

// warnMissingOSID 只记日志不拦。判据（2026-11-21 实测）：去掉 OSID 后 /app 302 到
// ServiceLogin?osid=1，带上就 200。只验过一个号，所以不硬拦，免得挡掉能用的号。
func warnMissingOSID(label, cookie string) {
	if hasCookieName(cookie, "OSID") {
		return
	}
	logf("[cookie] %s 里没有 OSID，gemini.google.com 会跳去登录页；请在 gemini.google.com 页面重新导出", label)
}

// accountAdd 往池里插一条。cookie 必须能取到非空的 SAPISID。
// 这是面板/API 手工添加走的路，用户当场看得到错误提示，拦下来是对的。
//
// 判据是**取不取得到值**，不是"字符串里出没出现过 SAPISID"：后者会把
// 一份没填的逐项模板（键名在、值全空）放进池子，存成一整段 JSON，
// 之后每次轮到它都注定失败。
func accountAdd(label, cookie, note string) (int64, error) {
	c, ok := normalizeCookie(cookie, "手工添加的 cookie")
	if !ok {
		return 0, fmt.Errorf("cookie 解析失败：既不是 \"k=v; k=v\" 串，也不是可识别的 JSON")
	}
	if extractSAPISID(c) == "" {
		return 0, fmt.Errorf("cookie 里没有 SAPISID，多半没复制全（需要 gemini.google.com 下的完整 cookie，至少含 SID / HSID / SSID / APISID / SAPISID / __Secure-1PSID）")
	}
	warnMissingOSID(label, c)
	return accountInsert(label, c, note)
}

// accountAdopt 是启动时导入既有配置专用的：**不做 SAPISID 检查**。
//
// 判据是「升级不能改变用户已有配置的可用性」。缺 SAPISID 的 cookie 在旧版是被
// 原样当 Cookie 头发出去的（只是算不出 SAPISIDHASH 授权头），能不能用由上游说了算 ——
// 不该在升级时被我们新加的校验拦下来，让用户悄无声息地退回匿名。只警告，
// 健康度会在面板上如实体现。
func accountAdopt(label, cookie, note string) (int64, error) {
	cookie, ok := normalizeCookie(cookie, label)
	if !ok {
		return 0, fmt.Errorf("cookie 解析失败")
	}
	if extractSAPISID(cookie) == "" {
		logf("[cookie] %s 里没有 SAPISID，算不出 SAPISIDHASH 授权头，可能只当匿名处理；"+
			"先按原样导入，请到面板核对", label)
	}
	warnMissingOSID(label, cookie)
	return accountInsert(label, cookie, note)
}

func accountInsert(label, cookie, note string) (int64, error) {
	cookie = strings.TrimSpace(cookie)
	if cookie == "" {
		return 0, fmt.Errorf("cookie 不能为空")
	}
	return insertID(
		`INSERT INTO accounts(label, cookie, status, note, created_at) VALUES (?,?,?,?,?)`,
		strings.TrimSpace(label), cookie, "enabled", strings.TrimSpace(note), time.Now().Unix())
}

// accountList 返回池里全部账号，按 id 升序。
func accountList() []CookieAccount {
	rows, err := getDB().Query(
		`SELECT id, label, cookie, status, note, created_at, last_used_at, last_ok_at, last_error, fail_count, proxy_id, authuser
		 FROM accounts ORDER BY id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []CookieAccount
	for rows.Next() {
		var a CookieAccount
		if err := rows.Scan(&a.ID, &a.Label, &a.Cookie, &a.Status, &a.Note,
			&a.CreatedAt, &a.LastUsedAt, &a.LastOkAt, &a.LastError, &a.FailCount, &a.ProxyID, &a.AuthUser); err != nil {
			continue
		}
		out = append(out, a)
	}
	return out
}

// accountByID 按 id 取一条，取不到返回 nil。
//
// 轮转会把新 cookie 写回库里，之后要用**库里那份**继续发请求 —— 手上那个
// CookieAccount 是轮转之前的快照，接着用等于把刚刷新的值扔掉。
func accountByID(id int64) *CookieAccount {
	var a CookieAccount
	err := getDB().QueryRow(
		`SELECT id, label, cookie, status, note, created_at, last_used_at, last_ok_at, last_error, fail_count, proxy_id, authuser
		 FROM accounts WHERE id=?`, id).
		Scan(&a.ID, &a.Label, &a.Cookie, &a.Status, &a.Note,
			&a.CreatedAt, &a.LastUsedAt, &a.LastOkAt, &a.LastError, &a.FailCount, &a.ProxyID, &a.AuthUser)
	if err != nil {
		return nil
	}
	return &a
}

// accountDelete 删除一条。
func accountDelete(id int64) error {
	_, err := getDB().Exec(`DELETE FROM accounts WHERE id=?`, id)
	return err
}

// accountSetStatus 改状态（enabled / disabled）。
func accountSetStatus(id int64, status string) error {
	if status != "enabled" && status != "disabled" {
		return fmt.Errorf("非法状态 %q", status)
	}
	_, err := getDB().Exec(`UPDATE accounts SET status=? WHERE id=?`, status, id)
	if err == nil && status == "enabled" {
		clearAccountBlocked(id)
	}
	return err
}

// accountUpdateMeta 改 label / note（不动 cookie 本身）。
func accountUpdateMeta(id int64, label, note string) error {
	_, err := getDB().Exec(`UPDATE accounts SET label=?, note=? WHERE id=?`,
		strings.TrimSpace(label), strings.TrimSpace(note), id)
	return err
}

// maxAuthUser 是账号序号上限。Google 一个浏览器最多同时登 10 个号，序号 0..9。
const maxAuthUser = 9

// accountSetAuthUser 改账号序号（/u/N 里的 N）。
func accountSetAuthUser(id int64, n int) error {
	if n < 0 || n > maxAuthUser {
		return fmt.Errorf("账号序号要在 0..%d 之间，收到 %d", maxAuthUser, n)
	}
	_, err := getDB().Exec(`UPDATE accounts SET authuser=? WHERE id=?`, n, id)
	return err
}

// accountCount 返回 (总数, enabled 数)。
func accountCount() (int, int) {
	var total, enabled int
	_ = getDB().QueryRow(`SELECT COUNT(*), SUM(CASE WHEN status='enabled' THEN 1 ELSE 0 END) FROM accounts`).
		Scan(&total, &enabled)
	return total, enabled
}

// kv 里记迁移/播种状态的键。
const (
	kvLegacyCookieDone = "legacy_single_cookie_migrated"
	kvSeededCookieID   = "seeded_cookie_id"
	kvSeededCookieVal  = "seeded_cookie_value"
)

// seedCookiesFromConfig 把启动参数和历史遗留的单 cookie 并进 cookie 池。
//
// cookie 原来也有两个入口：cookie 池，和「设置」页那个池空时才用的单 cookie 输入
// （值存 kv 的 google_cookie，或来自 --cookie-file）。跟静态代理同一个毛病 ——
// 单 cookie 路径返回的账号 ID 是 0，而 markAccountResult 开头就是 id<=0 直接返回，
// 于是**健康度一个字都不写**：fail_count 恒为 0、last_ok_at 恒为空，也没有轮转。
//
//   - kv 里的 google_cookie：一次性迁入，用独立标记记"迁过了"，原值不动
//   - cfg.CookieFile（--cookie-file）：声明式跟随，内容变了替换同一条记录
func seedCookiesFromConfig() {
	migrateLegacyCookie()
	syncSeededCookieFile()
}

// migrateLegacyCookie 一次性把 kv 里遗留的单 cookie 搬进池子。
// 三条保命规则：走 accountAdopt 不做 SAPISID 校验（旧路径不校验，升级不该改变
// 可用性）、入池成功才标记完成、不去动 kv 里原来的值（回滚到旧版仍可用）。
func migrateLegacyCookie() {
	if kvGet(kvLegacyCookieDone) == "1" {
		return
	}
	raw := strings.TrimSpace(kvGet("google_cookie"))
	if raw == "" {
		_ = kvSet(kvLegacyCookieDone, "1")
		return
	}
	cookie, ok := normalizeCookie(raw, "「设置」页的单 cookie")
	if !ok {
		return
	}
	if !poolHasCookie(cookie) {
		if _, err := accountAdopt("原单 cookie", cookie, "从「设置」页迁入"); err != nil {
			logf("[cookie] 「设置」页的单 cookie 迁入池子失败，原值保留、下次启动重试: %v", err)
			return
		}
		logf("[cookie] 「设置」页的单 cookie 已迁入 cookie 池")
	}
	_ = kvSet(kvLegacyCookieDone, "1")
}

// syncSeededCookieFile 让池子里跟着 --cookie-file 走一条记录。
//
// 跟 --proxy 同一套：文件内容变了就撤下旧的那条再建新的，而不是又加一条。
// 按内容去重挡不住这个 —— 定期轮换 cookie.txt 的部署会一次次往池子里堆死 cookie，
// 而它们仍然 enabled，仍然参与轮转，于是每 N 个请求就有一个注定失败。
// 内容没变时完全不碰池子，面板上的增删改停用都以面板为准。
func syncSeededCookieFile() {
	var cur string
	if cfg.CookieFile != "" {
		data, err := os.ReadFile(cfg.CookieFile)
		if err != nil {
			// 读不到就当没配过：宁可保持现状，也不能因为容器少挂一个卷
			// 就把用户在用的 cookie 撤下来。
			logf("[cookie] 读不了 --cookie-file %s，池子保持不变: %v", cfg.CookieFile, err)
			return
		}
		cur = strings.TrimSpace(string(data))
	}
	if cur != "" {
		if c, ok := normalizeCookie(cur, "--cookie-file"); ok {
			cur = c
		} else {
			return
		}
	}

	prev := kvGet(kvSeededCookieVal)
	if cur == prev {
		return
	}
	dropSeededCookie(prev)
	if cur == "" {
		_ = kvSet(kvSeededCookieVal, "")
		_ = kvSet(kvSeededCookieID, "")
		logf("[cookie] --cookie-file 已移除，对应的池子记录一并撤下")
		return
	}
	if poolHasCookie(cur) {
		_ = kvSet(kvSeededCookieVal, cur)
		_ = kvSet(kvSeededCookieID, "")
		return
	}
	id, err := accountAdopt("cookie-file", cur, "来自 --cookie-file")
	if err != nil {
		logf("[cookie] --cookie-file 入池失败: %v", err)
		return
	}
	_ = kvSet(kvSeededCookieVal, cur)
	_ = kvSet(kvSeededCookieID, strconv.FormatInt(id, 10))
	logf("[cookie] --cookie-file 的 cookie 已加入 cookie 池")
}

// dropSeededCookie 撤掉上一次由 --cookie-file 建的那条。
// 只在内容还是我们写进去的那份时才删——用户在面板改过就说明他接管了。
func dropSeededCookie(prevCookie string) {
	idStr := kvGet(kvSeededCookieID)
	if idStr == "" || prevCookie == "" {
		return
	}
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || id <= 0 {
		return
	}
	for _, a := range accountList() {
		if a.ID == id {
			if a.Cookie == prevCookie {
				if err := accountDelete(id); err != nil {
					logf("[cookie] 撤下旧的 --cookie-file 记录失败: %v", err)
				}
			}
			return
		}
	}
}

// 面板逐项填写模式列出的 cookie，同时也是拼串时的固定顺序。
// 顺序必须确定：同一份 cookie 若因键顺序不同拼出两种串，按内容去重就失效了。
var cookieTemplateOrder = []string{
	"SID", "HSID", "SSID", "APISID", "SAPISID", "__Secure-1PSID", "__Secure-1PSIDTS",
	"OSID",
}

// normalizeCookie 把各种输入形态归一化成池子要的裸 "k=v; k=v" 串。
//
// 吃这几种：
//   - 裸串，原样返回
//   - 旧单 cookie 路径的 {"cookie":"k=v; k=v","sapisid":"..."}
//   - 名字→值的对象 {"SID":"a","SAPISID":"b",...}
//   - 浏览器扩展导出的数组 [{"name":"SID","value":"a","domain":".google.com"},...]
//     以及 Playwright storageState {"cookies":[...]}，按 domain 过滤到 gemini.google.com
//
// 不归一化的话池子里会存进一整段 JSON，SAPISID 提取和后续请求全错。
func normalizeCookie(raw, who string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "[") {
		var arr []cookieJSONEntry
		if err := json.Unmarshal([]byte(raw), &arr); err != nil {
			logf("[cookie] %s 是 JSON 数组但解析失败，跳过: %v", who, err)
			return "", false
		}
		return joinCookieEntries(arr, who)
	}
	if !strings.HasPrefix(raw, "{") {
		return raw, true
	}
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		logf("[cookie] %s 是 JSON 但解析失败，跳过: %v", who, err)
		return "", false
	}
	// Playwright / Puppeteer 的 storageState：{"cookies":[{name,value,domain}...], "origins":[...]}
	if _, ok := m["cookies"].([]interface{}); ok {
		var st struct {
			Cookies []cookieJSONEntry `json:"cookies"`
		}
		if err := json.Unmarshal([]byte(raw), &st); err != nil {
			logf("[cookie] %s 的 cookies 数组解析失败，跳过: %v", who, err)
			return "", false
		}
		return joinCookieEntries(st.Cookies, who)
	}
	if c, ok := m["cookie"].(string); ok && strings.TrimSpace(c) != "" {
		return strings.TrimSpace(c), true
	}

	str := func(k string) string {
		s, _ := m[k].(string)
		return strings.TrimSpace(s)
	}
	var parts []string
	inTemplate := map[string]bool{}
	for _, k := range cookieTemplateOrder {
		inTemplate[k] = true
		if v := str(k); v != "" {
			parts = append(parts, k+"="+v)
		}
	}
	// 用户从 DevTools 多复制几项进来不能丢，附在模板字段后面按名字排序
	var extra []string
	for k := range m {
		if !inTemplate[k] && k != "sapisid" && str(k) != "" {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	for _, k := range extra {
		parts = append(parts, k+"="+str(k))
	}
	if len(parts) == 0 {
		logf("[cookie] %s 是 JSON 但一项非空值都没有，跳过", who)
		return "", false
	}
	return strings.Join(parts, "; "), true
}

// cookieJSONEntry 是浏览器扩展（Cookie-Editor / EditThisCookie / Get cookies.txt 的 JSON 版）
// 和 Playwright storageState 导出的单条 cookie。只用得到这三个字段。
type cookieJSONEntry struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Domain string `json:"domain"`
}

// cookieTargetHost 是这些 cookie 最终要发往的主机，用来按 domain 过滤导出文件。
const cookieTargetHost = "gemini.google.com"

// sensitiveCookieDomains are bearer-credential stores that must never be copied into
// the Gemini cookie pool, even if a browser export/extension includes them by mistake.
// The Gemini/host filter already drops them; this is an explicit defense-in-depth list.
var sensitiveCookieDomains = []string{
	"1password.com", "1passwordusercontent.com", "agilebits.com",
	"bitwarden.com", "lastpass.com", "dashlane.com", "keepersecurity.com",
	"proton.me", "protonmail.com", "keepass.info",
}

func isSensitiveCookieDomain(domain string) bool {
	d := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(domain), "."))
	if d == "" {
		return false
	}
	for _, blocked := range sensitiveCookieDomains {
		if d == blocked || strings.HasSuffix(d, "."+blocked) {
			return true
		}
	}
	return false
}

// cookieDomainMatches 按 RFC 6265 的 domain-match 规则判断这条 cookie 浏览器会不会发给
// gemini.google.com。导出"全部 cookie"时会混进 youtube.com、accounts.google.com 之类的，
// 那些不该进串里——尤其 accounts.google.com 也有一个 OSID，混进来会顶掉真正的那个。
// domain 为空（有些导出不带）就当匹配。
func cookieDomainMatches(domain string) bool {
	d := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(domain), "."))
	if d == "" {
		return true
	}
	return d == cookieTargetHost || strings.HasSuffix(cookieTargetHost, "."+d)
}

// joinCookieEntries 把导出的 cookie 数组拼成 "k=v; k=v"。保留导出里的原始顺序（接近浏览器
// 实际发送的顺序）；同名的按 domain 更具体的那条为准——host-only 的 gemini.google.com
// 优先于 .google.com。
func joinCookieEntries(arr []cookieJSONEntry, who string) (string, bool) {
	type kept struct {
		value  string
		domLen int
	}
	var order []string
	byName := map[string]kept{}
	for _, e := range arr {
		name := strings.TrimSpace(e.Name)
		val := strings.TrimSpace(e.Value)
		if name == "" || val == "" || isSensitiveCookieDomain(e.Domain) || !cookieDomainMatches(e.Domain) {
			continue
		}
		dl := len(strings.TrimPrefix(strings.TrimSpace(e.Domain), "."))
		if prev, ok := byName[name]; ok {
			if dl > prev.domLen {
				byName[name] = kept{val, dl}
			}
			continue
		}
		order = append(order, name)
		byName[name] = kept{val, dl}
	}
	if len(order) == 0 {
		logf("[cookie] %s 是 cookie 数组但没有发往 %s 的有效项，跳过", who, cookieTargetHost)
		return "", false
	}
	parts := make([]string, 0, len(order))
	for _, n := range order {
		parts = append(parts, n+"="+byName[n].value)
	}
	return strings.Join(parts, "; "), true
}

func poolHasCookie(cookie string) bool {
	for _, a := range accountList() {
		if a.Cookie == cookie {
			return true
		}
	}
	return false
}

// pickMu 把「SELECT 最久未用的号 + UPDATE 标记它刚用过」串成原子操作。
// 不加锁时两个并发请求会 SELECT 到同一个"最久未用"的号、各自 UPDATE，于是同一瞬间
// 双双用它，轮转形同虚设（CLAUDE.md 记的已知缺陷）。本进程内一把锁就够——限流器、
// 轮转调度、代理池都是进程内状态，这个反代天生单实例，不存在跨进程并发挑号；也就
// 不必为此上跨方言的事务/行锁（sqlite 无 FOR UPDATE、mysql 无 RETURNING，那条路
// 全是方言分支）。挑号只是一次极快的 SELECT+UPDATE，串行化的争用可忽略。
var pickMu sync.Mutex

// pickCookieAccount 从池里挑一个 enabled 账号，按 last_used_at 最久优先，
// 挑中后立刻把 last_used_at 记为现在（下次轮到别人）。池空返回 (nil,false)。
func pickCookieAccount() (*CookieAccount, bool) {
	return pickCookieAccountExcept(nil)
}

// pickCookieAccountExcept 同上，但跳过本次已经试过的账号。
//
// 存在的理由：一个 cookie 失效不该让整个请求失败。池子里 2 个号坏 1 个，
// 轮转会让大约一半请求撞上坏号 —— 表现就是"成功率莫名其妙很低"，而每次失败
// 看起来都像是上游的问题。
func pickCookieAccountExcept(skip map[int64]bool) (*CookieAccount, bool) {
	return pickCookieAccountWhere(skip, nil)
}

// pickCookieAccountWhere 同 pickCookieAccountExcept，另加一道 accept（nil = 都收）：
// 不收的号跳过，**也不记成刚用过**。
//
// 先判断再记：之前严格绑定下是先挑（挑中就把 last_used_at 记成现在）、再看它是不是绑在
// 别的出口上，不收的号也被记成刚用过。一个请求里撞上坏出口的号和被跳过的号记成同一秒，
// 同一秒按 id 排，下个请求又挑回撞坏出口的那个号——#132 里同一个号连撞 10 次就是这样。
//
// accept 在 pickMu 里跑，里面别做慢操作，也别再调挑号函数（会死锁）。
func pickCookieAccountWhere(skip map[int64]bool, accept func(*CookieAccount) bool) (*CookieAccount, bool) {
	pickMu.Lock()
	defer pickMu.Unlock()
	// 健康的排前面，同样健康的按最久未用轮转。
	//
	// 不这么排的话坏号会跟好号平起平坐地轮到，而挑到坏号时它没有绑定的出口，
	// 出口就按"无偏好"选了；等换号换到好号，出口已经定死 —— 于是好号的出口
	// 粘性被坏号带偏。实测 1 好 2 坏时出口在两个代理间对半分。
	rows, err := getDB().Query(
		`SELECT id, label, cookie, status, note, created_at, last_used_at, last_ok_at, last_error, fail_count, proxy_id, authuser
		 FROM accounts WHERE status='enabled' ORDER BY fail_count ASC, last_used_at ASC, id ASC`)
	if err != nil {
		return nil, false
	}
	defer rows.Close()
	for rows.Next() {
		var a CookieAccount
		if err := rows.Scan(&a.ID, &a.Label, &a.Cookie, &a.Status, &a.Note,
			&a.CreatedAt, &a.LastUsedAt, &a.LastOkAt, &a.LastError, &a.FailCount, &a.ProxyID, &a.AuthUser); err != nil {
			continue
		}
		if skip[a.ID] || (accept != nil && !accept(&a)) {
			continue
		}
		_, _ = getDB().Exec(`UPDATE accounts SET last_used_at=? WHERE id=?`, time.Now().Unix(), a.ID)
		return &a, true
	}
	return nil, false
}

// markCookieByStatus 按上游返回回写 cookie 健康度。
//
// 只把明确的鉴权失败（401/403）算作 cookie 的错。网络错误、代理失败、302 → sorry
// （IP 被 Google 拦）一律不计——实测住宅代理出口退化率高达 75%，把这些算进
// fail_count 会让它变成代理噪音，好 cookie 会被误伤成"失败最多"。
//
// statusCode 为 0 表示压根没拿到响应（网络层失败）。
func markCookieByStatus(id int64, statusCode int, errStr string) {
	switch {
	case statusCode == 200:
		markAccountResult(id, true, "")
	case statusCode == 401 || statusCode == 403:
		markAccountResult(id, false, errStr)
	default:
		// 其余情况责任不在 cookie，不动它的健康度
	}
}

// markAccountResult 请求结束后回写结果：成功清零 fail_count 并记 last_ok_at；
// 失败累加 fail_count 并记 last_error。
//
// 注意 last_ok_at 的语义是"这个 cookie 参与的请求成功过"，**不等于"cookie 仍然
// 有效"**：cookie 过期后 Gemini 不报错，只是把你当匿名用户，纯文本请求照样 200。
// 要真正验有效性，最省事的判据是请求 gemini-4-hydrogen：cookie 有效时服务端回报
// "4 Hydrogen"，失效时静默降级成 3.5 Flash-Lite。（xsrf.go 取 token 时
// 若页面里没有 SNlM0e，也会当场判定 cookie 失效。）
func markAccountResult(id int64, ok bool, errStr string) {
	if id <= 0 {
		return
	}
	if ok {
		clearAccountBlocked(id)
		_, _ = getDB().Exec(
			`UPDATE accounts SET last_ok_at=?, fail_count=0, last_error='' WHERE id=?`,
			time.Now().Unix(), id)
		return
	}
	_, _ = getDB().Exec(
		`UPDATE accounts SET fail_count=fail_count+1, last_error=? WHERE id=?`,
		truncate(errStr, 200), id)
	autoDisableIfDead(id)
}

// maxCookieAuthFailures 是连续几次鉴权失败之后自动停用账号。
//
// 只有 401/403 会累加 fail_count（见 markCookieByStatus），网络错误和被 Google 拦
// 都不算，所以连着 3 次基本等于 cookie 真的没了。取 3 不取 1：偶发的 XSRF 页面抖动
// 也会走到这条路上，一次就停用会误伤。
const maxCookieAuthFailures = 3

// autoDisableIfDead 把连续失败到头的账号停用。
//
// 为什么要自动停：挑号是 `ORDER BY fail_count ASC` ——坏号排在最后，但**池子里只剩
// 坏号时它照样会被选中**，于是每个请求都要把它试一遍才轮到报错。而 fail_count 只有
// 成功才清零，死号永远不会自己好，等于让每个请求都为它付一次 XSRF 往返。
//
// 停用而不是删除：cookie 是用户导入的数据，判断可能出错（比如出口连续被拦也可能
// 表现成鉴权失败），留着让用户在面板上看到并自己决定。
func autoDisableIfDead(id int64) {
	var fails int64
	var status string
	err := getDB().QueryRow(`SELECT fail_count, status FROM accounts WHERE id=?`, id).
		Scan(&fails, &status)
	if err != nil || status != "enabled" || fails < maxCookieAuthFailures {
		return
	}
	if _, err := getDB().Exec(
		`UPDATE accounts SET status='disabled' WHERE id=? AND status='enabled'`, id); err == nil {
		logf("[cookie] 账号 #%d 连续 %d 次鉴权失败，已自动停用", id, fails)
	}
}

// checkDead 记最近一次检测明确判为失效的号（id → 结论），给「删除已失效」当候选依据。
// 只在内存里，重启就清空；检测通过时清掉。断网、拿不到出口这类「检测不了」不改它。
var (
	checkDeadMu sync.Mutex
	checkDead   = map[int64]string{}
)

func recordCheckDead(id int64, detail string) {
	checkDeadMu.Lock()
	checkDead[id] = detail
	checkDeadMu.Unlock()
}

func clearCheckDead(id int64) {
	checkDeadMu.Lock()
	delete(checkDead, id)
	checkDeadMu.Unlock()
}

// deadCandidate 是「删除已失效」的一个候选号。
type deadCandidate struct {
	ID     int64  `json:"id"`
	Label  string `json:"label"`
	Reason string `json:"reason"`
}

// deadAccountCandidates 列出可以当「已失效」删掉的号。删除不可恢复，只收确定死了的：
//   - 自动停用的：停用状态且连续鉴权失败 >= maxCookieAuthFailures。用户手动停用的号
//     失败次数不会到这个数（停用后没人用它），不会被当成候选。
//   - 最近一次检测判为失效、之后没成功过的：fail_count 还 > 0（成功一次就清零）。
//
// 断网、被 /sorry 拦、只失败过一两次的号都不算。
func deadAccountCandidates() []deadCandidate {
	checkDeadMu.Lock()
	checked := make(map[int64]string, len(checkDead))
	for id, d := range checkDead {
		checked[id] = d
	}
	checkDeadMu.Unlock()
	var out []deadCandidate
	for _, a := range accountList() {
		var reason string
		switch {
		case a.Status != "enabled" && a.FailCount >= maxCookieAuthFailures:
			reason = fmt.Sprintf("连续 %d 次鉴权失败，已自动停用：%s", a.FailCount, a.LastError)
		case checked[a.ID] != "" && a.FailCount > 0:
			reason = "检测结果：" + checked[a.ID]
		default:
			continue
		}
		out = append(out, deadCandidate{ID: a.ID, Label: accountDisplayName(&a), Reason: reason})
	}
	return out
}

// checkSlotWait 是检测账号时等出口并发槽位的上限。同一个出口同时最多 per_ip_concurrent
// 个请求，满了 acquireSlot 直接报错不排队；一键检测是并行跑的，号一多必然撞上。检测
// 不急，等一下比报「拿不到出口」有用。
const checkSlotWait = 30 * time.Second

// acquireCheckSlot 是会等的 acquireSlot：只在「瞬时并发满了」时每 200ms 重试，直到 wait
// 用完。每分钟 / 每小时额度满了不等（要等几十秒到一小时），照原样报错。
func acquireCheckSlot(preferProxyID int64, wait time.Duration) (Proxy, bool, error) {
	deadline := time.Now().Add(wait)
	for {
		p, ok, err := acquireSlot(preferProxyID)
		var rl *RateLimitError
		if ok || !errors.As(err, &rl) || rl.Reason != "concurrent" || !time.Now().Before(deadline) {
			return p, ok, err
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// CookieCheck 是一次 cookie 有效性检测的结果。
type CookieCheck struct {
	ID    int64  `json:"id,omitempty"`    // 一键检测的结果里才填
	Label string `json:"label,omitempty"` // 同上
	OK    bool   `json:"ok"`
	// Dead：明确是 cookie 失效（页面没有登录态、401/403、跳登录页且不是 #144 那种会话
	// 还活着的情况，判据同 markXSRFFailure）。断网、被 /sorry 拦、拿不到出口时 OK 和
	// Dead 都是 false：说明不了号的死活。
	Dead      bool   `json:"dead"`
	Detail    string `json:"detail"`
	ProxyName string `json:"proxy_name"`
	TookMs    int64  `json:"took_ms"`
}

// checkAccountCookie 判断一条 cookie 还有没有登录态。
//
// 判据是 /app 页面里有没有 SNlM0e：cookie 失效时 Gemini 不报错，只是把你当匿名
// 用户，纯文本请求照样 200 —— 所以不能拿"请求成功"当有效性判据。这个页面没有
// SNlM0e 就说明服务端没认这个登录态。
//
// 只抓页面，不发对话，不消耗生成配额。
func checkAccountCookie(a CookieAccount) CookieCheck {
	t0 := time.Now()
	picked, ok, err := acquireCheckSlot(a.ProxyID, checkSlotWait)
	if !ok {
		return CookieCheck{Detail: "拿不到出口：" + err.Error()}
	}
	defer releaseSlot(picked.ID)
	proxyURL := picked.URL
	name := picked.Name
	if name == "" {
		name = "直连"
	}

	// 先作废缓存，否则可能拿到几分钟前的旧结论，检测就没意义了
	invalidateXSRF(a.Cookie)
	_, err = getXSRF(a.Cookie, a.AuthUser, proxyURL)
	took := time.Since(t0).Milliseconds()
	if err != nil {
		// 断网、被拦这类不是 cookie 的错，不动健康度（也不算成功）
		markXSRFFailure(a.ID, err)
		detail := explainCookieFailure(err)
		if loginRedirectWhileAlive(a.ID, err) {
			detail = "页面跳到了登录页，但这个号刚换发过 1PSIDTS、会话还活着，这次不计失败，稍后再检测"
		}
		dead := xsrfErrBlamesCookie(err) && !loginRedirectWhileAlive(a.ID, err)
		if dead {
			recordCheckDead(a.ID, detail)
		}
		return CookieCheck{Dead: dead, Detail: detail, ProxyName: name, TookMs: took}
	}
	markAccountResult(a.ID, true, "")
	clearCheckDead(a.ID)
	detail := "登录态有效"
	if extractSAPISID(a.Cookie) == "" {
		detail += "，但缺 SAPISID（算不出授权头，部分接口会被当匿名）"
	}
	return CookieCheck{OK: true, Detail: detail, ProxyName: name, TookMs: took}
}

// explainCookieFailure 把底层错误翻成运维看得懂的结论。
func explainCookieFailure(err error) string {
	var se *appPageStatusError
	if errors.As(err, &se) {
		switch se.BlockKind {
		case appPageBlockSuspended:
			return "账号被封禁或停用：Google 将 /app 重定向至账号停用页（" + se.Location + "）"
		case appPageBlockConsent:
			return "账号需要确认隐私/条款：请先在浏览器打开 gemini.google.com 完成同意页（" + se.Location + "）"
		case appPageBlockUnavailable:
			return "该账号或当前地区不可用 Gemini：可能受地区/年龄或 Workspace 管理员策略限制（" + se.Location + "）"
		}
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "no SNlM0e"):
		return "cookie 已失效：页面能打开但没有登录态，请求会被当匿名处理"
	// sorry 要排在 302 前面：跳 /sorry 也是 302，那是出口被拦不是 cookie 失效
	case strings.Contains(msg, "HTTP 429"), strings.Contains(msg, "sorry"):
		return "出口被上游限流，换个代理再试（不是 cookie 的问题）"
	case strings.Contains(msg, "缺 OSID"):
		return "cookie 缺 OSID：gemini.google.com 现在要求这一项，请在 gemini.google.com 页面重新导出"
	case strings.Contains(msg, "HTTP 302"):
		return "cookie 无效：被重定向到登录页"
	default:
		return "检测失败：" + msg
	}
}

// bindAccountProxy 记住这个账号这次用的出口，下次优先复用。
func bindAccountProxy(accountID, proxyID int64) {
	if accountID <= 0 {
		return
	}
	_, _ = getDB().Exec(`UPDATE accounts SET proxy_id=? WHERE id=?`, proxyID, accountID)
}

// accountDisplayName 面板/记录里显示的账号名，没填标签就用 #id。
func accountDisplayName(a *CookieAccount) string {
	if a.Label != "" {
		return a.Label
	}
	return fmt.Sprintf("#%d", a.ID)
}

// mergeSetCookie 把响应下发的 Set-Cookie 合并进现有 cookie 串。
//
// 服务端几乎每个响应都在刷新 SIDCC / __Secure-1PSIDCC / __Secure-3PSIDCC
// （2 小时抓包里 batchexecute 就刷了 468 次），浏览器收下再带回去。一直发旧值的
// 客户端会被判定为过期会话 —— 实测不合并的号活一两小时就失效。
//
// 顺序保持原样、新键追加在后：cookie 顺序本身不影响语义，但保持稳定能让
// poolHasCookie 那类按内容比对的地方不至于每次都认成新值。
func mergeSetCookie(cookie string, setCookie []string) string {
	if len(setCookie) == 0 {
		return cookie
	}
	updates := map[string]string{}
	for _, sc := range setCookie {
		first := strings.TrimSpace(strings.SplitN(sc, ";", 2)[0])
		i := strings.Index(first, "=")
		if i <= 0 {
			continue
		}
		name, val := first[:i], first[i+1:]
		// 删除指令（过期时间在过去 + 空值）不能当成新值写进去
		if val == "" && strings.Contains(strings.ToLower(sc), "expires=thu, 01 jan 1970") {
			continue
		}
		updates[name] = val
	}
	if len(updates) == 0 {
		return cookie
	}
	var parts []string
	seen := map[string]bool{}
	for _, kv := range splitCookiePairs(cookie) {
		seen[kv[0]] = true
		if v, ok := updates[kv[0]]; ok {
			parts = append(parts, kv[0]+"="+v)
			continue
		}
		parts = append(parts, kv[0]+"="+kv[1])
	}
	for name, val := range updates {
		if !seen[name] {
			parts = append(parts, name+"="+val)
		}
	}
	return strings.Join(parts, "; ")
}

// cookieIdentity 取能代表"这是哪个账号"的那几项。
//
// SAPISID 用来算授权头、__Secure-1PSID 是会话主键，两者都不随刷新变化（2 小时
// 抓包里 0 次变动，变的只有 *SIDCC 和 *SIDTS 那两族）。所以它们变了就说明这份
// cookie 已经不是原来那个账号了。
func cookieIdentity(cookie string) string {
	var sapisid, psid string
	for _, kv := range splitCookiePairs(cookie) {
		switch kv[0] {
		case "SAPISID":
			sapisid = kv[1]
		case "__Secure-1PSID":
			psid = kv[1]
		}
	}
	return sapisid + "|" + psid
}

// updateAccountCookie 把刷新后的 cookie 写回账号。
//
// 写之前先比对身份：合并 Set-Cookie 时上游理论上可以把整套会话换掉（比如响应里
// 带了另一个账号的 SID），照单全收就等于把 A 号的凭据写进 B 号那一行。之后这个号
// 在面板上显示的还是原来的标签，实际发出去的却是别人的会话，而且**完全静默**。
// 身份对不上就不写，宁可让这次刷新白费。
func updateAccountCookie(id int64, cookie string) {
	if id <= 0 || cookie == "" {
		return
	}
	var cur string
	if err := getDB().QueryRow(`SELECT cookie FROM accounts WHERE id=?`, id).Scan(&cur); err == nil {
		if got, want := cookieIdentity(cookie), cookieIdentity(cur); got != want {
			logf("[cookie] 账号 #%d 的刷新结果身份对不上，已丢弃不写回", id)
			return
		}
	}
	_, _ = getDB().Exec(`UPDATE accounts SET cookie=? WHERE id=?`, cookie, id)
}

// markXSRFFailure 记一次取 XSRF（抓 /app）失败：是 cookie 的错才累加失败计数，
// 断网、出口被拦不记（见 xsrfErrBlamesCookie）；跳登录页但会话刚证明过还活着的
// 也不记（见 loginRedirectWhileAlive）。
func markXSRFFailure(id int64, err error) {
	var shared *sharedXSRFError
	if errors.As(err, &shared) {
		return // 同一次抓取的失败由去抓的那个请求记，见 sharedXSRFError
	}
	if loginRedirectWhileAlive(id, err) {
		logf("[cookie] 账号 #%d 抓 /app 跳到登录页，但 %s 内哨兵刚换发过 1PSIDTS，会话还活着，不计失败",
			id, sessionAliveWindow)
		return
	}
	if xsrfErrBlamesCookie(err) {
		var se *appPageStatusError
		if errors.As(err, &se) {
			switch se.BlockKind {
			case appPageBlockSuspended, appPageBlockConsent, appPageBlockUnavailable:
				markAccountBlocked(id, string(se.BlockKind), se.Error(), accountBlockCooldown)
			}
		}
		markAccountResult(id, false, err.Error())
	}
}

// loginRedirectWhileAlive 判断这次 /app 失败是不是「跳登录页，但会话刚证明过还活着」。
//
// /app 302 到 accounts.google.com 有两种来源：
//   - cookie 缺 OSID：2026-11-21 实测去掉 OSID 每次都跳 ServiceLogin?osid=1，带上就 200，
//     是 cookie 的错，要重新导出。
//   - #144：带着 OSID，同一份 cookie 几秒之内 /app 一次 200 一次 302，同一时段哨兵每轮都
//     换发出新 1PSIDTS，对话也照常回答。多轮续接路径上甚至是「抓页面失败 → 轮转换发成功
//     → 再抓还是 302 → 记失败」，刚证明完活着就记它死，三次自动停用。
//
// 所以只有带着 OSID、且这个号刚被哨兵证明活着（sessionProvenAlive）时才不算 cookie 的错，
// 这次照样换号，跟跳 /sorry 一样。缺 OSID 的、没有换发记录的（Chrome 设备绑定号、票真死了）
// 照旧记失败——302 一律不记的话，真死又恰好表现为 302 的号永远不会被停用。
//
// 怎么证伪：有带 OSID 的号哨兵一直换发成功，/app 却一直 302 不恢复、对话也全部失败——
// 那这种 302 也可能是真失效，这条豁免就错了（这种号在这条判据下不会被自动停用，
// 只会每次被挑中时白抓一次页面再换号）。
func loginRedirectWhileAlive(id int64, err error) bool {
	var se *appPageStatusError
	if !errors.As(err, &se) || se.MissingOSID {
		return false
	}
	if se.BlockKind != appPageBlockLogin {
		return false
	}
	return sessionProvenAlive(id)
}

// xsrfErrBlamesCookie 判断取 XSRF（抓 /app）失败是不是 cookie 的错。
//
// 只有这几种算：页面打开了但没有 SNlM0e（被当匿名）、401/403、3xx 跳到
// accounts.google.com（登录页或账号停用）、consent.google.com（同意页）、
// gemini.google.com/unavailable（账号或地区不可用）。网络层错误（EOF、超时、
// 代理连不上）、跳 /sorry、429、5xx 都是出口或上游的问题，算进 fail_count 会让
// 好号在断网或代理抖动时连续 3 次被自动停用。
func xsrfErrBlamesCookie(err error) bool {
	if err == nil {
		return false
	}
	if strings.Contains(err.Error(), "no SNlM0e") {
		return true
	}
	var se *appPageStatusError
	if !errors.As(err, &se) {
		return false
	}
	switch {
	case se.Status == 401 || se.Status == 403:
		return true
	case se.BlockKind == appPageBlockLogin ||
		se.BlockKind == appPageBlockSuspended ||
		se.BlockKind == appPageBlockConsent ||
		se.BlockKind == appPageBlockUnavailable:
		return true
	}
	return false
}

// xsrfErrBlamesExit 判断取 XSRF（抓 /app）失败要不要记到出口头上（recordProxyResult）。
//
// 算出口的：网络层错误（EOF、超时、代理连不上）、跳 /sorry（出口被 Google 拦）、429。
// 不算的：cookie 的错（缺 SNlM0e、401/403）、跳登录页（缺 OSID 或 #144 那种上游抖动）、
// 5xx（上游自己的错）、等别的请求那次抓取拿到的错（由去抓的请求记，见 sharedXSRFError）。
//
// 之前抓 /app 的失败一律不记：带 cookie 的请求第一步就是抓 /app，出口断了走不到
// StreamGenerate（只有那里记），于是死出口永远不熔断，绑在它上面的号每个请求都撞一次（#132）。
//
// 怎么证伪：出口本身正常，却因为这里记的失败被熔断（比如某类 /app 网络错误其实是 Google
// 那边的抖动，换出口也一样）——那这类错误就不该算出口的。
func xsrfErrBlamesExit(err error) bool {
	if err == nil {
		return false
	}
	var shared *sharedXSRFError
	if errors.As(err, &shared) {
		return false
	}
	if errors.Is(err, errMissingXSRFToken) || errors.Is(err, errXSRFFlightAborted) {
		return false
	}
	var se *appPageStatusError
	if errors.As(err, &se) {
		return se.Status == 429 || strings.HasPrefix(se.Location, "www.google.com/sorry")
	}
	return true
}

// accountSyncResult 是 accountSync 的结果：动作是 added / updated / unchanged。
type accountSyncResult struct {
	ID     int64  `json:"id"`
	Action string `json:"action"`
}

// accountSync 是浏览器扩展定时推 cookie 用的「有就更新、没有就新建」。
//
// 找哪一行，按顺序：
//  1. 同一会话（cookieIdentity：SAPISID + __Secure-1PSID）且同一账号序号 —— 正常的定时刷新
//  2. 同标签（不分大小写、非空）且同一账号序号 —— 用户重新登录过，会话换了但还是这个号
//  3. 都没有就新建
//
// 账号序号必须一起比：同一串 cookie 可以按不同 /u/N 导入成几个号（见面板说明），
// 只比会话会把 /u/1 的刷新写进 /u/0 那行。
//
// 写入时清掉失败计数。被**自动停用**的号（fail_count 到了阈值）一并重新启用——
// 它停用的原因就是 cookie 失效，现在换了新的；用户手动停用的（fail_count 没到阈值）不动。
func accountSync(label string, authuser int, cookie string) (accountSyncResult, error) {
	if authuser < 0 || authuser > maxAuthUser {
		return accountSyncResult{}, fmt.Errorf("账号序号要在 0..%d 之间", maxAuthUser)
	}
	c, ok := normalizeCookie(cookie, "扩展推送的 cookie")
	if !ok {
		return accountSyncResult{}, fmt.Errorf("cookie 解析失败：既不是 \"k=v; k=v\" 串，也不是可识别的 JSON")
	}
	if extractSAPISID(c) == "" {
		return accountSyncResult{}, fmt.Errorf("cookie 里没有 SAPISID，浏览器可能没登录 Google")
	}
	label = strings.TrimSpace(label)
	warnMissingOSID(label, c)

	accts := accountList()
	var hit *CookieAccount
	ident := cookieIdentity(c)
	for i := range accts {
		if accts[i].AuthUser == authuser && cookieIdentity(accts[i].Cookie) == ident {
			hit = &accts[i]
			break
		}
	}
	if hit == nil && label != "" {
		for i := range accts {
			if accts[i].AuthUser == authuser && strings.EqualFold(strings.TrimSpace(accts[i].Label), label) {
				hit = &accts[i]
				break
			}
		}
	}

	if hit == nil {
		id, err := accountInsert(label, c, "由浏览器扩展同步")
		if err != nil {
			return accountSyncResult{}, err
		}
		if authuser != 0 {
			if err := accountSetAuthUser(id, authuser); err != nil {
				return accountSyncResult{}, err
			}
		}
		return accountSyncResult{ID: id, Action: "added"}, nil
	}

	if hit.Cookie == c && hit.FailCount == 0 {
		return accountSyncResult{ID: hit.ID, Action: "unchanged"}, nil
	}
	reenable := hit.Status == "disabled" && hit.FailCount >= maxCookieAuthFailures
	status := hit.Status
	if reenable {
		status = "enabled"
	}
	if _, err := getDB().Exec(
		`UPDATE accounts SET cookie=?, fail_count=0, last_error='', status=? WHERE id=?`,
		c, status, hit.ID); err != nil {
		return accountSyncResult{}, err
	}
	clearAccountBlocked(hit.ID)
	if reenable {
		logf("[cookie] 账号 #%d 收到新 cookie，已从自动停用中恢复", hit.ID)
	}
	return accountSyncResult{ID: hit.ID, Action: "updated"}, nil
}
