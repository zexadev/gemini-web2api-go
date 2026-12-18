package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"
	"github.com/google/uuid"
)

// Gemini 服务端认的模型 id，来自 batchexecute?rpcids=otAQ7b 返回的权威清单。
const (
	hexFlash36   = "fbb127bbb056c959" // 3.6 Flash
	hexFlashLite = "cf41b0e0dd7d53e5" // 3.5 Flash-Lite
	hexPro31     = "9d8ca3786ebdfbea" // 3.1 Pro
	// 3.7 Flash：按账号灰度放出。hex 是 otAQ7b 里 3.7 条目的**主 hex**（第一个元素），
	// 两个独立已灰度账号的清单里都是它、且有 3.7 号的用户实测发它回报 "3.7 Flash"
	// （issue #4 / PR #11）。注意别用 compat 列表里那个 797f3d0293f288ad —— 那是
	// "当前 Flash" 泛指针，老批次号发它拿到的是 3.6，会冒充 3.7。老批次号发这个主 hex
	// 会干净降级成 3.5 Flash-Lite（跟 3.1 Pro 一样），所以 gate 成要 cookie。
	hexFlash38 = "56fdd199312815e2" // 3.8 Flash（原记 3.7；Google 把这个 hex 原地升成 3.8，HAR 响应帧显示名已是 "3.8 Flash"）
	// Helium（原 4 Hydrogen）：3.8 Flash 那个槽被原地升级，仍用同一个 hex + Mode=1。
	// 2026-12-18 实测已登录账号发 mode 1 回报 "Helium"；匿名请求仍需登录并可能降级。
	// Hydrogen 的旧模型 ID 保留作兼容别名。
	// 来源：上游 issue #74 及公开 otAQ7b 清单样本（2026-11-13）：
	// https://github.com/azrinaldi/gemini-stealth-bridge/blob/ace32031a4ba9576d9f1d913c996e03d9bb6d087/internal/gemini/registry_names_test.go
	// 匿名拿不稳：mode 1 回 Flash-Lite，mode 6 是 Auto、按问题挑（2026-11-30 实测），所以仍要登录。
	hexHydrogen4 = hexFlash38
	// 4 Argon（#35）：otAQ7b 清单里主 hex 95a4c0abcba24364、短名 Argon、代号 Argon4p0、
	// 显示名 "4 Argon"。付费/Ultra 号专属。实测**真正选中它靠的是 MODE=8（header 下标 14 /
	// inner[79]），不是 hex**：借来的 Ultra 号上，hex=Argon 配 mode=1 回报 "3.8 Flash"（mode 1
	// 那个模型），hex=3.8Flash 配 mode=8 反而回报 "4 Argon"——mode 决定、hex 被忽略。所以 Argon
	// 条目的 Mode 必须填 8。仍按浏览器把 hex 配成 Argon 主 hex（最忠实、将来若改回认 hex 也不塌）。
	hexArgon4 = "95a4c0abcba24364"
	// 4 Neon（#84）：otAQ7b 里主 hex e6fa609c3fa255c0、短名 Neon、代号 Neon4p0、「Deeper analysis」，Mode=3。
	// 它接替的是 3.1 Pro 的位置：同一个 mode，compat hex 列表里就有 hexPro31。2026-11-19 Ultra 号实测
	// mode 3 回报 "4 Neon"、思考档回报 "4 Neon High" 带思考链；免费号 11-17 请求 mode 3 挂到超时。
	hexNeon4 = "e6fa609c3fa255c0"
)

// innerSlots 是 payload 里 inner 数组的长度。浏览器发 97-98 槽，我们原来只开 80，
// 于是 inner[80]（扩展思考）连位置都没有、想填也填不进去。
//
// 加长本身是安全的：曾经把它从 80 加到 102 来试 inner[79] 会不会复活，结论是不会
// —— 模型选择完全由 x-goog-ext-525001261-jspb header 决定，长度不影响。
const innerSlots = 99

// inner[80] / 模型 header 下标 15 的取值：1=普通，2=扩展思考。
//
// **只在登录态生效**：匿名请求带上它服务端静默忽略，回报的仍是普通模型、思考链 0
// 字符（对齐登录态抓包参数复测 3 组，8 次全灭）。所以带这个的模型跟 3.1 Pro 一样，
// 没 cookie 时不暴露。
const (
	thinkingNormal   = 1
	thinkingExtended = 2
	// thinkingMedium 是 4 Argon 网页 UI「中等」思考档的线值（低=1 / 高=2 / 中=4）。
	// 判据：2026-10-19 的 processSession 抓包里选中档时 think 槽（新协议字段 #81 =
	// 老 inner[80]）发的就是 4；与 #37 自述一致。中档的思考在服务端内部完成、响应
	// 不吐思考链，所以不映射 reasoning_content。
	thinkingMedium = 4
)

// ModelConfig holds the server-side model id plus the legacy MODE_CATEGORY value.
type ModelConfig struct {
	// HexID 走 x-goog-ext-525001261-jspb header，是服务端唯一认的模型开关。
	// 实测：不发这个 header 时 inner[79] 取 1..6 全部落到 3.5 Flash-Lite；
	// header 写 3.6 而 inner[79] 写 6 时拿到的是 3.6 —— header 压过 inner[79]。
	HexID string
	Mode  int
	Desc  string
	// Thinking 为真时填 inner[80]=2，即网页 UI 上的「扩展思考」。跟 HexID 正交
	// —— 三个模型都能开，不是某个专属模型。
	Thinking bool
	// ThinkWire >0 时直接作为思考档线值（header 下标15 / inner[80]），覆盖 Thinking
	// 推出的 1/2。用于 4 Argon「中等」档（=thinkingMedium=4）。两者都不设 = 普通(1)。
	ThinkWire int
	// Tool 非 0 时填 inner[49]，让服务端换后端模型生成媒体产物（14=生图 Nano Banana
	// / 21=音乐 Lyria）。产物不在 StreamGenerate 响应里，要再走 hNvQHb 拿下载链、
	// 用下载 host 认的 cookie 子集下回原始字节，见 media.go。跟登录态绑定：匿名请求
	// 这个会被静默降级成一句「Are you signed in?」文本。
	Tool int
	// Upstream 是真用上这个模型时服务端自报的显示名（不含思考档后缀："3.1 Pro High"
	// 记 "3.1 Pro"）。strict_model 拿它判静默降级，空 = 不判（媒体工具回报的是
	// "Nano Banana 2" 这类后端名）。只能用显示名：跟它并排的 hex 现在不管实际用了
	// 哪个模型都回 Flash-Lite 的那个。
	Upstream string
	// Retired 非空 = 上游已经不提供这个模型，值是给客户端看的原因。这种模型不进模型列表，
	// 请求直接 400 回这句话，不发上游（发了要么挂到超时、要么被静默换成别的模型）。
	// 名字留在表里而不是删掉，是为了让老配置拿到的是「下线了，换 X」而不是「unknown model」。
	Retired string
	// UpstreamAliases 仅用于已确认的上游改名：旧客户端名仍接受原显示名和新显示名。
	// 显式请求新模型时不接受旧显示名，避免把尚未升级的账号当成新模型。
	UpstreamAliases []string
	// AnonMode >0 时，匿名请求（没带 cookie）发这个 mode 而不是 Mode。匿名和登录态下同一个 mode
	// 拿到的模型不一样（2026-11-30 实测）：匿名 mode 1 = 3.5 Flash-Lite；匿名 mode 6 = 网页的 Auto，
	// 按问题自己挑（"hi there" 6/6 回 4 Hydrogen，"Remember the code word … Reply only OK" 6/6 回 3.5 Flash-Lite）。
	// 免费登录号 mode 1 和 mode 6 都回过 4 Hydrogen（只用简单问题测过）。
	AnonMode int
	// VideoAspect is the inner[55] aspect code for video: 16 = 16:9 (default), 17 = 9:16.
	VideoAspect int
	// ToolOption 是工具的选项编号，发在 inner[55]=[[ToolOption]]（编号取自 otAQ7b 的选项组，
	// 2026-12-15 抓包）：生图工具 14 下 64=GIF（toolOptionGIF）。视频的画幅仍走 VideoAspect。
	ToolOption int
	// PinAccountID forces the request onto one cookie-pool account (no fallback to
	// others). Required to continue a conversation, which lives in that account.
	PinAccountID int64
	// Cont, when set, sends this request as the next turn of an existing Gemini
	// conversation (used for video extension: "reply to the video").
	Cont *ConvRef
}

// wireMode 返回实际发出去的 mode（inner[79] / 模型 header 下标 14）：匿名且配了 AnonMode 时用它。
func (mc ModelConfig) wireMode(signedIn bool) int {
	if !signedIn && mc.AnonMode > 0 {
		return mc.AnonMode
	}
	return mc.Mode
}

// ConvRef identifies the turn to continue: conversation id, the previous turn's
// response id and response-candidate id, and that turn's index (first turn = 0).
type ConvRef struct {
	CID, RID, RCID string
	Turn           int
}

// thinkWire 返回思考档线值（填 header 下标15 / inner[80]）：ThinkWire 显式指定优先，
// 否则 Thinking→扩展(2)、默认普通(1)。对现有模型取值跟旧的 normal/extended 逐字一致。
func (mc ModelConfig) thinkWire() int {
	if mc.ThinkWire > 0 {
		return mc.ThinkWire
	}
	if mc.Thinking {
		return thinkingExtended
	}
	return thinkingNormal
}

// 只暴露服务端清单（batchexecute?rpcids=otAQ7b）里真实存在的模型。
// 旧的 gemini-3.5-flash / -thinking / -thinking-lite / gemini-auto /
// gemini-flash-lite 别名已移除：它们在服务端没有对应条目，留着只会让人
// 以为有五种不同的模型可选。
var Models = map[string]ModelConfig{
	// 匿名时：mode 1 固定回 3.5 Flash-Lite，mode 6 是 Auto（按问题在 Helium 和 3.5 Flash-Lite 之间挑）。
	// 默认模型匿名走 Auto，至少有机会拿到 Helium；flash-lite 匿名走 mode 1，名实相符。
	"gemini-3.6-flash":      {HexID: hexFlash36, Mode: 1, AnonMode: 6, Upstream: "3.6 Flash", UpstreamAliases: []string{"4 Hydrogen", "Helium"}, Desc: "Default Flash route: Helium when signed in; anonymously the web app's Auto (Helium or 3.5 Flash-Lite, picked per question)"},
	"gemini-3.5-flash-lite": {HexID: hexFlashLite, Mode: 6, AnonMode: 1, Upstream: "3.5 Flash-Lite", Desc: "Fastest, lightweight (anonymous; signed-in free accounts get Helium instead)"},
	// 3.1 Pro 的位置（mode 3）现在是 4 Neon（2026-11-19 Ultra 号实测回报 "4 Neon"）。名字留着兼容老配置，
	// 跟 gemini-4-neon 是同一条路由。11-16 那次 mode 3 在 Ultra 号上回报 3.5 Flash-Lite，当时清单里还没有 Neon。
	"gemini-3.1-pro": {HexID: hexPro31, Mode: 3, Upstream: "3.1 Pro", UpstreamAliases: []string{"4 Neon"}, Desc: "alias of gemini-4-neon (upstream replaced 3.1 Pro with 4 Neon); needs a signed-in PAID/Ultra Google account"},
	// 3.8 Flash：Google 把原 3.7 那个 hex 原地升级了；登录账号现已迁移 de facto 到 Helium。
	// gemini-3.7-flash 保留为别名（同 hex）。
	"gemini-3.8-flash":  {HexID: hexFlash38, Mode: 1, Upstream: "3.8 Flash", UpstreamAliases: []string{"4 Hydrogen", "Helium"}, Desc: "Legacy Flash route, now Helium; needs a signed-in Google account"},
	"gemini-3.7-flash":  {HexID: hexFlash38, Mode: 1, Upstream: "3.8 Flash", UpstreamAliases: []string{"4 Hydrogen", "Helium"}, Desc: "alias of gemini-3.8-flash (same route, now Helium)"},
	"gemini-4-hydrogen": {HexID: hexHydrogen4, Mode: 1, Upstream: "Helium", UpstreamAliases: []string{"4 Hydrogen"}, Desc: "Legacy model ID; routes to Gemini Helium; needs a signed-in Google account"},
	"gemini-helium":     {HexID: hexHydrogen4, Mode: 1, Upstream: "Helium", Desc: "Gemini Helium; needs a signed-in Google account"},
	// 4 Argon（#35）：Mode=8 是真正的选择开关（见 hexArgon4 注释）。付费/Ultra 号专属，
	// 免费号发它会被静默换成别的模型（11-16 是 3.5 Flash-Lite，11-19 是 4 Hydrogen），所以 gate 成要 cookie（modelNeedsLogin）。
	// 2026-11-16 Ultra 号实测：mode 8 现在回报 "4 Carbon"（otAQ7b 里 hex 95a4… 显示名「4 Carbon」、
	// 代号 Carbon4p0）。Argon 这个名字留着兼容老配置，gemini-4-carbon 是同一条路由的新名字。
	"gemini-4-argon":  {HexID: hexArgon4, Mode: 8, Upstream: "4 Argon", UpstreamAliases: []string{"4 Carbon"}, Desc: "alias of gemini-4-carbon (upstream renamed 4 Argon to 4 Carbon); needs a signed-in PAID/Ultra Google account"},
	"gemini-4-carbon": {HexID: hexArgon4, Mode: 8, Upstream: "4 Carbon", UpstreamAliases: []string{"4 Argon"}, Desc: "4 Carbon (most complex work); needs a signed-in PAID/Ultra Google account (free accounts get switched to Helium)"},
	// 4 Neon（#84）：Mode=3 选中它，付费号专属。
	"gemini-4-neon": {HexID: hexNeon4, Mode: 3, Upstream: "4 Neon", UpstreamAliases: []string{"3.1 Pro"}, Desc: "4 Neon (deeper analysis); needs a signed-in PAID/Ultra Google account"},

	// 扩展思考版。inner[80]=2 跟模型 hex 正交，都能开；但只在登录态生效，
	// 所以跟 3.1 Pro 一样在没 cookie 时不暴露。
	"gemini-3.6-flash-thinking":      {HexID: hexFlash36, Mode: 1, Thinking: true, Upstream: "3.6 Flash", UpstreamAliases: []string{"4 Hydrogen", "Helium"}, Desc: "3.6 Flash with extended thinking; needs a signed-in cookie"},
	"gemini-3.5-flash-lite-thinking": {HexID: hexFlashLite, Mode: 6, Thinking: true, Upstream: "3.5 Flash-Lite", Desc: "3.5 Flash-Lite with extended thinking; needs a signed-in cookie"},
	"gemini-3.1-pro-thinking":        {HexID: hexPro31, Mode: 3, Thinking: true, Upstream: "3.1 Pro", UpstreamAliases: []string{"4 Neon"}, Desc: "alias of gemini-4-neon-thinking; needs a signed-in PAID/Ultra account"},
	"gemini-3.8-flash-thinking":      {HexID: hexFlash38, Mode: 1, Thinking: true, Upstream: "3.8 Flash", UpstreamAliases: []string{"4 Hydrogen", "Helium"}, Desc: "Legacy Flash route with extended thinking, now Helium; needs a signed-in Google account"},
	"gemini-3.7-flash-thinking":      {HexID: hexFlash38, Mode: 1, Thinking: true, Upstream: "3.8 Flash", UpstreamAliases: []string{"4 Hydrogen", "Helium"}, Desc: "alias of gemini-3.8-flash-thinking"},
	// 同一路由的扩展思考（think=2），不是其他账号清单里独立的 Mode=5 Thinking 模型。
	// 实测 Ultra 号回报 "4 Hydrogen High"；免费号回报普通 "4 Hydrogen"（没有 High 档）。
	"gemini-4-hydrogen-thinking": {HexID: hexHydrogen4, Mode: 1, Thinking: true, Upstream: "Helium", UpstreamAliases: []string{"4 Hydrogen"}, Desc: "Legacy Hydrogen ID with extended thinking; now routes to Helium; needs a signed-in cookie"},
	"gemini-helium-thinking":     {HexID: hexHydrogen4, Mode: 1, Thinking: true, Upstream: "Helium", Desc: "Gemini Helium with high thinking effort; needs a signed-in cookie"},
	// 4 Neon + 扩展思考：实测回报 "4 Neon High"，思考链走 [4][0][37][0][0]。
	"gemini-4-neon-thinking": {HexID: hexNeon4, Mode: 3, Thinking: true, Upstream: "4 Neon", UpstreamAliases: []string{"3.1 Pro"}, Desc: "4 Neon with extended thinking; currently answers at the normal tier (the request slot that stops Neon from hanging disables High); needs a signed-in PAID/Ultra account"},
	// Medium thinking tier (think wire value 4, low=1 / medium=4 / high=2)
	// for Helium (and its legacy Hydrogen ID) and Neon, matching the three effort levels in the Gemini web UI.
	// Medium thinking is done server-side and emits no reasoning_content, so Thinking stays false.
	"gemini-4-hydrogen-thinking-medium": {HexID: hexHydrogen4, Mode: 1, ThinkWire: thinkingMedium, Upstream: "Helium", UpstreamAliases: []string{"4 Hydrogen"}, Desc: "Legacy Hydrogen ID at Medium effort; now routes to Helium; needs a signed-in cookie"},
	"gemini-helium-thinking-medium":     {HexID: hexHydrogen4, Mode: 1, ThinkWire: thinkingMedium, Upstream: "Helium", Desc: "Gemini Helium at Medium thinking effort (thinks server-side, no reasoning_content); needs a signed-in cookie"},
	"gemini-4-neon-thinking-medium":     {HexID: hexNeon4, Mode: 3, ThinkWire: thinkingMedium, Upstream: "4 Neon", UpstreamAliases: []string{"3.1 Pro"}, Desc: "4 Neon at the Medium thinking tier (thinks server-side, no reasoning_content); needs a signed-in PAID/Ultra account"},
	// 4 Argon + 扩展思考：Mode=8（选 Argon）+ inner[80]=2（上游现在把这档叫 "High"）。
	// 实测回报 "4 Argon High" 且带思考链（硬题 985 字符，走既有 [4][0][37][0][0] 路径，
	// 无需改抽取代码）→ 映射成 reasoning_content。付费/Ultra 专属。
	// 2026-11-16 起 mode 8 要带 inner[49]=40 才不挂，而它会关掉思考档：现在回报普通 "4 Carbon"
	// （见 streamGenerateOnce 里 mode 8 那段）。名字留着，等找到兼得的办法。
	"gemini-4-argon-thinking": {HexID: hexArgon4, Mode: 8, Thinking: true, Upstream: "4 Argon", UpstreamAliases: []string{"4 Carbon"}, Desc: "4 Carbon/Argon with extended thinking; currently answers at the normal tier (the request slot that stops mode 8 from hanging disables High); needs a signed-in PAID/Ultra account"},
	// 中档：think 线值 4（高档是 2）。中档思考在服务端内部完成、不吐思考链，所以不设
	// Thinking（不期望 reasoning_content），登录门控靠 hexArgon4 + thinkWire。
	"gemini-4-argon-thinking-medium": {HexID: hexArgon4, Mode: 8, ThinkWire: thinkingMedium, Upstream: "4 Argon", UpstreamAliases: []string{"4 Carbon"}, Desc: "4 Argon at the Medium thinking tier (thinks server-side, no reasoning_content); needs a signed-in PAID/Ultra account"},

	// 媒体生成。inner[49] 一填，服务端换后端模型出图/出乐；产物走 hNvQHb + 下载 host
	// 取回，以 base64 data URL 塞进 content 返回。都要登录态，没 cookie 时不暴露。
	"gemini-image": {HexID: hexFlash36, Mode: 1, Tool: toolImage, Desc: "Image generation (Nano Banana); returns a base64 data URL; needs a signed-in cookie"},
	"gemini-music": {HexID: hexFlash36, Mode: 1, Tool: toolMusic, Desc: "Music generation (Lyria, ~30s); returns a base64 data URL; needs a signed-in cookie"},
	// 动图：生图工具 + 选项 64，上游走视频那条异步链路，成品在 hNvQHb 里（见 fetchGIFArtifacts）。
	"gemini-gif":   {HexID: hexFlash36, Mode: 1, Tool: toolImage, ToolOption: toolOptionGIF, Desc: "Animated GIF generation (async, ~30-60s, 640x360); returns a base64 data URL; needs a signed-in cookie (verified on a paid account)"},
	"gemini-video": {HexID: hexFlash36, Mode: 1, Tool: toolVideo, Desc: "Video generation (Veo, async); returns a base64 data URL; needs a signed-in cookie (usually a paid account)"},
	// 画布：生成 immersive 交互 HTML 文档，内联返回（不是二进制、不用下载）。要登录态。
	"gemini-canvas": {HexID: hexFlash36, Mode: 1, Tool: toolCanvas, Desc: "Canvas: generates an interactive HTML document (returned inline as a ```html block); needs a signed-in cookie"},
}

// fallbackDefaultModel 是默认模型被下线时换上的那个。
const fallbackDefaultModel = "gemini-3.6-flash"

// hasCookie 表示 cookie 池里有没有可用账号。决定 3.1 Pro 是否出现在模型列表里。
func hasCookie() bool {
	_, enabled := accountCount()
	return enabled > 0
}

// modelNeedsLogin 判断一个模型是否必须登录态才真正生效。匿名请求这批会被服务端
// 静默换成别的模型、思考链消失、媒体工具变成一句 "Are you signed in?" 文本。是
// 「没 cookie 时排除哪些模型」和「#20 匿名优先要不要占一个 cookie 账号」共用的单一判据。
//
// 按 HexID + Thinking + Tool 判：Helium (formerly Hydrogen) 和付费档的 hex（Pro/Neon/Carbon）一律要登录，
// 其余登录模型都被 Thinking 或 Tool 覆盖。
func modelNeedsLogin(mc ModelConfig) bool {
	return mc.HexID == hexPro31 || mc.HexID == hexFlash38 || mc.HexID == hexArgon4 || mc.HexID == hexNeon4 || mc.Thinking || mc.ThinkWire > 0 || mc.Tool > 0
}

// anonFirstEligible 判断「匿名优先」开关下这次请求能不能走匿名（不占 cookie 账号）：
// 开关开着 + 没带附件 + 模型不需要登录态。附件（图/视频）在对话里引用必须登录
// （匿名会被上游回 1100），所以带附件时一律挑号。开关关着永远返回 false（保持旧行为：
// 池里有号就用号）。
func anonFirstEligible(mc ModelConfig, hasAttachment bool) bool {
	return rtCfg().AnonFirst && !hasAttachment && !modelNeedsLogin(mc)
}

// applyMode8Slots：4 Argon（mode 8）按浏览器 processSession 抓包补齐槽位（protobuf 字段 N == inner[N-1]，
// 2026-11-09 实测）。不补的话付费号上请求会挂起没有回应。BotGuard 槽位 inner[3]/[4] 留空。
//
// 起作用的是 inner[49]=40（2026-11-16 Ultra 号，同一程序逐槽交替实测）：带它 15/15 成功，
// 只带另外 7 个槽 0/3，什么都不带 9/27。代价是它会关掉思考档——带它时 -thinking 回报普通
// "4 Carbon"，不带才回 "4 Carbon High"。两者怎么兼得要浏览器选 High 时的上行帧才能对，
// 现在先保证不挂。其余 7 个槽照抓包保留，单独测过无害。
func applyMode8Slots(inner []interface{}) {
	inner[6] = []interface{}{1}
	inner[30] = []interface{}{}
	inner[49] = 40
	inner[68] = 2
	inner[83] = 1
	inner[91] = 1
	inner[96] = 1
	inner[98] = 1
}

// applyNoHangSlots 给付费号容易挂起的 mode 补槽。signedIn 为真表示这次带登录 cookie，
// tier 是 jSf9Qc 查到的档位（> 1 付费、tierWorkspace 是 Workspace 号、0 查不到，见 tier.go），
// tw 是思考档（header 下标 15）。
func applyNoHangSlots(inner []interface{}, mode int, signedIn bool, tier int, tw int) {
	// Some paid accounts return BardErrorInfo 1061 when inner[49]=40 is sent,
	// despite reporting a paid tier from jSf9Qc. This opt-in workaround uses
	// the Workspace slot behavior for signed-in requests without changing the
	// tier used elsewhere (for example, context-limit routing).
	if signedIn && os.Getenv("GEMINI_WEB_NO_HANG_49") == "1" {
		tier = tierWorkspace
	}
	paid := tier > 1
	if mode == 8 {
		applyMode8Slots(inner)
	}
	// 付费号的 mode 1（4 Hydrogen）/ mode 6（付费号上是 Auto，实测也回报 4 Hydrogen）不带
	// botguard 时会时不时挂起（#118）。2026-12-02 Ultra 号新旧两版同窗交替各 5 次：不带 49
	// Hydrogen 一次拖到 48 秒、mode 6 一次 60 秒超时另两次 37 / 48 秒；带 40 全部 5-9 秒。
	// 看图请求不带 49 这轮 5/5 正常，但它走的也是 mode 1，一并补上。
	// 思考档不补：不带 49 的 Hydrogen High 这轮 5/5、11-30 3/3 都没挂，带了反而回报普通档。
	// 免费号不补：免费号不带 49 正常，补了只会让临时对话失效。档位查不到按免费号处理。
	if signedIn && paid && (mode == 1 || mode == 6) && tw == thinkingNormal {
		inner[49] = 40
	}
	// 4 Neon（mode 3）同理：付费号上不带 botguard（inner[3]/[4]）就挂，inner[49]=40 绕得过去。
	// 2026-11-30 Ultra 号同一程序交替：不带 49 普通 0/5、-thinking 0/3 全挂到超时；带 40 普通
	// 5/5、-thinking 3/3，但 -thinking 只回报普通 "4 Neon"（High 没了）。Neon 只有付费号能用，
	// 所以不用查档位。只在登录态发：匿名带 49=40 会 0.2 秒回空响应。
	if mode == 3 && signedIn {
		inner[49] = 40
	}
	// Workspace 号（#146）例外：带 49=40 请求 Neon / Carbon，上游 0.2 秒回 1061「Gemini isn't
	// available for your account」，提报人 3 个号 100% 出现。同号对照：49=0 时 Neon、Neon High、
	// Carbon 都正常（8-15 秒），完全不填 49 的 Carbon 挂起；浏览器的 Carbon 请求发的也是 49=0。
	// Hydrogen 不受影响（Workspace 不算付费号，本来就不补）。mode 8 其余槽照旧，91=1、98=1 跟
	// 浏览器一致。我们手上没有 Workspace 号，这条按提报人的对照数据改。
	if signedIn && tier == tierWorkspace && (mode == 3 || mode == 8) {
		inner[49] = 0
	}
}

// temporaryChatEligible 判断这次请求该不该走网页端原生「临时对话」（inner[45]=1，#34）。
//
// 与 multi_turn 冲突：临时对话不进会话列表，而 multi_turn 要按历史认出续接、靠服务端
// 留着这串对话——两个一起开，续接那半就没了。所以 multi_turn 开着时一律不发 inner[45]，
// 由 multi_turn 决定会话怎么留。调用点还会再要求有登录 cookie：匿名本来就不落账号，
// 发 inner[45] 是没验过的无谓偏离。
func temporaryChatEligible() bool {
	return rtCfg().TemporaryChat && !rtCfg().MultiTurn
}

// temporaryChatFor 在 temporaryChatEligible 之上再排除视频和音乐：这两种的产物下载链只在
// hNvQHb 会话历史里，而临时对话的会话 hNvQHb 只回一个空壳（2026-12-03 Ultra 号，#102：
// 视频开临时对话 3/3 取回失败、hNvQHb 约 266 字节无下载链，只去掉 inner[45] 那次取回 MP4；
// 音乐同样失败）。生图不受影响，链接在生成响应里。不留会话改由取回后的自动删会话兜底。
// 动图（gemini-gif）走的是视频那条链路，成品也只在 hNvQHb 里，一样排除。
func temporaryChatFor(mc ModelConfig) bool {
	return temporaryChatEligible() && mc.Tool != toolVideo && mc.Tool != toolMusic && mc.ToolOption != toolOptionGIF
}

// toolOptionGIF 是生图工具（14）的「GIF」格式选项（otAQ7b 选项组 247：65=图片、64=GIF）。
const toolOptionGIF = 64

// gifPrompt 在提示词前写明要 GIF。真正让上游出动图的是提示词，选项 64 只是照浏览器发：
// 2026-12-15 付费号老协议实测，只发 64、提示词不提 GIF 2/2 出静态图；提示词写 GIF、不发 64 2/2 出动图；
// 两者都有 6/6 出动图（其中一次带了输入图）。
func gifPrompt(prompt string) string {
	return "Create an animated GIF: " + prompt
}

// availableModels 返回当前配置下值得暴露的模型。
//
// 没配 cookie 时排除要登录的模型：匿名请求它们会被静默降级成 3.5 Flash-Lite，
// 客户端还以为自己用上了。与其让它"成功"，不如直接不提供、让选型时就报错。
// 上游已下线的（Retired）不管有没有 cookie 都排除。
func availableModels() map[string]ModelConfig {
	cookie := hasCookie()
	out := make(map[string]ModelConfig, len(Models))
	for k, v := range Models {
		if v.Retired != "" || (!cookie && modelNeedsLogin(v)) {
			continue
		}
		out[k] = v
	}
	return out
}

// resolveModel maps a model name to its config.
//
// "name@think=N" 后缀会被剥掉并忽略。旧版本把它写进 inner[17] 当思考深度，
// 那是误读：抓包显示 inner[17] 是会话内的轮次索引（首轮 [[0]]，带会话 id 的
// 第二轮 [[1]]，逐轮递增），跟思考深度无关。我们每次都开新会话，该值恒为 0。
// 后缀不报错只忽略，避免打断已经配了这个写法的客户端。
func resolveModel(modelName string) (string, ModelConfig, error) {
	if idx := strings.Index(modelName, "@think="); idx >= 0 {
		modelName = modelName[:idx]
	}
	mc, ok := availableModels()[modelName]
	if !ok {
		if full, exists := Models[modelName]; exists && full.Retired != "" {
			return "", ModelConfig{}, fmt.Errorf("%s is retired: %s", modelName, full.Retired)
		}
		if full, exists := Models[modelName]; exists && !hasCookie() {
			downgrade := "are silently downgraded to 3.5 Flash-Lite"
			if full.Tool > 0 {
				downgrade = "are silently downgraded to a plain \"Are you signed in?\" text reply"
			}
			return "", ModelConfig{}, fmt.Errorf(
				"%s is unavailable without a Google account cookie: anonymous requests for it "+
					"%s. Add a cookie in the admin panel (Cookie pool) or via --cookie-file to enable it",
				modelName, downgrade)
		}
		return "", ModelConfig{}, fmt.Errorf("unknown model: %s", modelName)
	}
	return modelName, mc, nil
}

// StreamResult holds raw body + per-request proxy + timing info.
type StreamResult struct {
	// Emitted 是流式模式下已经通过 onDelta 发出去的文本；非流式为空。
	Emitted string
	Raw     string
	// Reasoning 是模型的思考链（只有 3.1 Pro 会产出）。
	// 上游每次都发，我们以前只取正文、把它扔了。
	Reasoning string
	// EmittedReasoning 是流式下已经通过 onReasoning 发出去的思考链；非流式为空。
	EmittedReasoning string
	// UpstreamModel 是服务端在响应帧 [42] 里自报的模型显示名。
	// 跟请求的模型未必一致：gemini-3.1-pro 匿名时被静默降级成 3.5 Flash-Lite，
	// 只看请求名根本发现不了，所以这个字段要一直记着。
	UpstreamModel string
	ProxyID       int64
	ProxyName     string
	// 用了 cookie 池里的哪个账号，0 = 匿名。失败的请求也要带上——
	// 排查"加了 cookie 就大面积失败"时，最需要知道的正是失败那条用的哪个号。
	AccountID    int64
	AccountLabel string
	// Conversation ids of this turn (cid, rid, rcid), so a caller can continue it.
	ConvCID, ConvRID, ConvRCID string
	TTFBMs                     int64
	TotalMs                    int64
	// Artifacts 是媒体模型（生图/音乐）取回的产物原始字节，非媒体模型为空。
	Artifacts []MediaArtifact
	// MediaErr 记媒体产物取回失败的原因：生成本身 200 了、但走 hNvQHb / 下载那步挂了。
	// 调用方据此报错，而不是返回一个只有文字没有图的「半成功」。
	MediaErr error
}

// RateLimitError 表示所有 IP slot 都达到了限流上限。
// HTTP handler 看到这个错时返回 429 给客户端。
type RateLimitError struct {
	Reason  string // "concurrent" / "rpm" / "rph"
	ProxyID int64  // 0 = 直连 slot 满
	// Bound：strict_proxy_binding 开着，账号绑定的那个出口（ProxyID）用不上，没换到别的出口。
	Bound bool
}

func (e *RateLimitError) Error() string {
	if e.Bound {
		return fmt.Sprintf("account's bound proxy #%d unavailable (%s) and strict_proxy_binding is on", e.ProxyID, e.Reason)
	}
	if e.ProxyID == 0 {
		return "direct IP slot full: " + e.Reason + " limit reached (configure proxies to scale)"
	}
	return "all proxy slots full: " + e.Reason + " limit reached"
}

// acquireSlot 选一个有容量的 slot 给本次请求用。
// 优先级：代理池里有容量的代理 → 直连。
// 全满返回 *RateLimitError。
//
// 调用方拿到 (proxy, ok=true) 必须配 deferred releaseSlot()。
func acquireSlot(preferProxyID int64) (Proxy, bool, error) {
	// 1. 先试代理池（如果配了）
	proxyMu.RLock()
	hasProxies := len(proxyCache) > 0
	proxyMu.RUnlock()

	if hasProxies && preferProxyID > 0 && rtCfg().StrictProxyBinding {
		// 严格绑定：只认这个号绑的出口，满了/冷却中就报错让调用方换号，不换 IP。
		// 绑定已失效（代理删了或手动禁用）时往下照常轮询，调用方会重绑。
		if p, ok, reason, bound := pickBoundProxy(preferProxyID); bound {
			if ok {
				return p, true, nil
			}
			return Proxy{}, false, &RateLimitError{Reason: reason, ProxyID: preferProxyID, Bound: true}
		}
	}
	if hasProxies {
		if p, ok, reason := pickProxyPreferring(preferProxyID); ok {
			return p, true, nil
		} else if !rtCfg().FallbackDirect {
			if reason == "unavailable" {
				return Proxy{}, false, fmt.Errorf("proxy_unavailable: all configured proxies are disabled or in circuit-breaker cooldown")
			}
			return Proxy{}, false, &RateLimitError{Reason: reason, ProxyID: -1}
		}
		// 代理池里有代理但一个都用不上（限流满 / 全禁用 / 全熔断且没过冷却）。
		// 默认**不退回直连** —— 配了代理池就意味着不想让上游看到本机 IP，
		// 悄悄直连等于把这个前提废掉，而且日志上只是几条普通请求，很难发现。
		// 要可用性优先于隐藏 IP 的部署可以打开 fallback_direct。
		if ok, reason := trySlotAcquire(0); ok {
			logf("[proxy] 代理池无可用出口，本次退回直连（fallback_direct 已开）")
			return Proxy{}, true, nil
		} else {
			return Proxy{}, false, &RateLimitError{Reason: reason, ProxyID: 0}
		}
	}

	// 2. 没配代理池 → 用直连 slot（id=0）
	if ok, reason := trySlotAcquire(0); ok {
		return Proxy{}, true, nil // ProxyID=0 表示直连
	} else {
		return Proxy{}, false, &RateLimitError{Reason: reason, ProxyID: 0}
	}
}

// 一个请求最多试几个 cookie。池子大时挨个试到底会让失败请求拖很久，
// 而连试 3 个都不行基本说明是池子整体的问题，不是撞上个别坏号。
const maxCookieTries = 3

// releaseSlot 释放占用。proxyID=0 表示直连。
func releaseSlot(proxyID int64) {
	slotRelease(proxyID)
}

// deltaTracker 把上游的累积帧转成增量。
//
// 上游每帧带的是**到目前为止的全文**，不是新增部分，所以要跟已发出的做前缀
// 比对。帧之间偶尔不满足前缀关系（模型改写、或 clean 掉的 artifact 落在边界
// 上）。已发出的内容收不回来，所以用 resyncOffset 在新帧里找到旧版那段对应的
// 结尾，从那里接着发：客户端只差改写的那几个字，后面不丢也不重复（#135 #137）。
// 之后 emitted 记新帧全文，后续帧照常前缀比对；收尾由调用方用 remainingText 补齐。
//
// 已知的一种改写：上游吐 URL 途中先把半截包成 `[http://10.9](http://10.9)`，下一帧
// 再改成完整链接（#111）。半截链接一旦发出，之后每帧都对不上前缀，整段正文被丢掉。
// 所以帧尾还没稳定的 URL / 自动链接先扣住不发（trimUnstableTrailingLink），等后面的
// 字符到了再发；回复真以 URL 结尾的，由收尾的 remainingOf 补发。
type deltaTracker struct {
	emitted  string
	diverged bool // 出现过前缀失配（测试和排查用）
}

var (
	trailingAutoLinkRe = regexp.MustCompile(`\[https?://[^\s\]]+\]\(https?://[^\s)]+\)$`)
	trailingOpenLinkRe = regexp.MustCompile(`\[https?://[^\s\]]*(?:\]\([^)]*)?$`)
	trailingBareURLRe  = regexp.MustCompile(`https?://[^\s)\]>` + "`" + `"'<]+$`)
	// 帧尾半截的引用标记（[ / [cite / [cite: 1 …）：下一帧补全后会被 stripCiteMarkers 删掉，
	// 先发出去就跟已发正文对不上前缀了。
	trailingCiteRe = regexp.MustCompile(`\[(?:c(?:i(?:t(?:e(?:_[a-z]*|:[^\]\n]*)?)?)?)?)?$`)
)

// trimUnstableTrailingLink 去掉帧尾还没稳定的 URL / Markdown 自动链接片段（来自 #111）。
func trimUnstableTrailingLink(s string) string {
	for _, re := range []*regexp.Regexp{trailingAutoLinkRe, trailingOpenLinkRe, trailingBareURLRe, trailingCiteRe} {
		if loc := re.FindStringIndex(s); loc != nil {
			return s[:loc[0]]
		}
	}
	return s
}

// Push 吃进一帧的累积全文，返回相对上一次的增量；没有新增时返回 ""。
// 前缀失配时从对齐点续发，记一条日志：位置和长度够判断是哪种改写，不含正文。
func (d *deltaTracker) Push(fullText string) string {
	safe := trimUnstableTrailingLink(cleanGeminiText(fullText))
	if len(safe) <= len(d.emitted) {
		return ""
	}
	if !strings.HasPrefix(safe, d.emitted) {
		d.diverged = true
		resume, cp, cost := resyncOffset(d.emitted, safe)
		logf("[stream] 上游改写了已发出的正文，从对齐点续发：已发 %d 字节，新帧 %d 字节，公共前缀 %d 字节，续发点 %d，对齐代价 %d",
			len(d.emitted), len(safe), cp, resume, cost)
		d.emitted = safe
		return safe[resume:]
	}
	delta := safe[len(d.emitted):]
	d.emitted = safe
	return delta
}

func commonPrefixLen(a, b string) int {
	n := min(len(a), len(b))
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	return i
}

// pinnedAccountError 表示 PinAccountID 指定的号用不了：Err 为 nil 是号被删 / 停用，
// 否则是登录态失效（Err 是取 XSRF 的错）。调用方靠它判断「换下一个号」，不比文案。
type pinnedAccountError struct {
	ID  int64
	Err error
}

func (e *pinnedAccountError) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("account #%d is not available (deleted or disabled)", e.ID)
	}
	return fmt.Sprintf("pinned account #%d is not signed in: %v", e.ID, e.Err)
}

func (e *pinnedAccountError) Unwrap() error { return e.Err }

// streamGenerate POSTs to Gemini's StreamGenerate endpoint and returns raw body
// plus proxy/timing telemetry for the metrics layer.
// The 80-slot inner array is verbatim from the Python reference.
// onDelta 非 nil 时开启真流式：上游每写一帧就解析一次，跟已发出的内容做前缀
// diff，把新增部分立刻回调出去。上游每帧带的是累积全文而不是增量，diff 必须
// 自己做。一旦已经吐过内容就不再重试——重试会让客户端收到重复文本。
func streamGenerate(prompt, latest string, mc ModelConfig,
	onDelta, onReasoning func(string)) (*StreamResult, error) {
	return streamGenerateWithFiles(prompt, latest, mc, nil, onDelta, onReasoning)
}

// fileRef 是一个已上传附件的引用。
type fileRef struct {
	Ref  string // 上传返回的路径，形如 /contrib_service/ttl_1d/…
	Name string // 展示给模型看的文件名
	Kind int    // 附件类型：1=图片，3=文本/普通文件
	Mime string // 内容类型，服务端按它决定怎么解析附件
}

// streamGenerateWithFiles 同上，但可以带附件。
//
// 附件填 inner[0][3]，形状 [[[ref, 1], "文件名"], …]。附件只在登录态可用：
// 匿名能把文件传上去，但对话里一引用就被服务端回 1100。
func streamGenerateWithFiles(prompt, latest string, mc ModelConfig, pending []pendingUpload,
	onDelta, onReasoning func(string)) (*StreamResult, error) {
	// strict_model 换号：被降级的号记冷却、本次排除，换下一个号重来。上限跟 XSRF 换号
	// 一样是 maxCookieTries——连着几个号都降级，说明池子整体见底，不是撞上个别号。
	exclude := map[int64]bool{}
	var res *StreamResult
	var err error
	for try := 0; try < maxCookieTries; try++ {
		next, nextErr := streamGenerateOnce(prompt, latest, mc, pending, onDelta, onReasoning, exclude)
		var exhausted *ModelDowngradedError
		if try > 0 && errors.As(nextErr, &exhausted) && exhausted.Reported == "" {
			// 换号时已经没号可挑：报上一个号真实的降级（带自报模型名），补上解冻时间
			var last *ModelDowngradedError
			if errors.As(err, &last) {
				last.RetryAfter = exhausted.RetryAfter
			}
			return res, err
		}
		res, err = next, nextErr
		if !retryOnAnotherAccount(res, err, mc, exclude) {
			return res, err
		}
	}
	return res, err
}

func streamGenerateOnce(prompt, latest string, mc ModelConfig, pending []pendingUpload,
	onDelta, onReasoning func(string), exclude map[int64]bool) (*StreamResult, error) {
	var files []fileRef

	// 先挑号，再按它上次绑的出口挑代理 —— 同一个账号要尽量固定从同一个 IP 出去，
	// 否则一个号在几十个出口之间跳，在 Google 眼里就是账号共享的特征。
	//
	// 挑号排在 acquireSlot 之前不违反「取 XSRF 必须走正式出口」：挑号只读库、
	// 不发请求，真正发请求的是下面的 getXSRF，它在拿到 slot 之后。
	// #20 匿名优先：不需要登录态能力时不占用 cookie 账号，走匿名省额度（见 anonFirstEligible）。
	// 带附件（图/视频）时不能走匿名——下面 uploadBytes 那段会因 cookieStr=="" 直接报错。
	var acct *CookieAccount
	skip := exclude
	if mc.PinAccountID > 0 {
		a := accountByID(mc.PinAccountID)
		if a == nil || a.Status != "enabled" {
			// 记上指定的号：账号是 0 的失败记录在面板上显示成「匿名」，会被当成走了匿名（#138）
			res := &StreamResult{AccountID: mc.PinAccountID}
			if a != nil {
				res.AccountLabel = accountDisplayName(a)
			}
			return res, &pinnedAccountError{ID: mc.PinAccountID}
		}
		acct = a
	} else if !anonFirstEligible(mc, len(pending) > 0) || tokensExceed(prompt, freeContextTokens) {
		// 匿名优先也不走匿名：正文超过匿名的上限，只有付费号读得下
		a, s, err := pickAccountForModel(mc, skipFreeAccountsFor(prompt, exclude))
		if err != nil {
			return &StreamResult{}, err
		}
		acct, skip = a, s
	}
	preferProxy := int64(0)
	if acct != nil {
		preferProxy = acct.ProxyID
	}

	// 出错时也要把「用了哪个号 / 哪个出口」带回去，否则失败记录里全是空白。
	// picked 是拿到 slot 之后才填的，闭包捕获它，后面每次 attrib 都带上当时的出口。
	var picked Proxy
	var cookieID int64
	var cookieLabel string
	attrib := func(err error) (*StreamResult, error) {
		return &StreamResult{
			AccountID: cookieID, AccountLabel: cookieLabel,
			ProxyID: picked.ID, ProxyName: picked.Name,
		}, err
	}

	// 通过限流器拿一个 slot（代理或直连）。所有 slot 满 → 直接 429。
	p, slotOK, slotErr := acquireSlot(preferProxy)
	// strict_proxy_binding：这个号绑的出口用不上，就换一个号（它有自己的出口），不换 IP。
	// 换不到号就报绑定出口不可用（429），不能落到 pickAccountForModel 的「全池降级」那个错。
	var bindErr *RateLimitError
	if !slotOK && acct != nil && mc.PinAccountID == 0 && errors.As(slotErr, &bindErr) && bindErr.Bound {
		busy := map[int64]bool{}
		for id := range skip {
			busy[id] = true
		}
		for !slotOK && errors.As(slotErr, &bindErr) && bindErr.Bound {
			busy[acct.ID] = true
			next, ok := pickCookieAccountExcept(busy)
			if !ok {
				break
			}
			acct = next
			p, slotOK, slotErr = acquireSlot(acct.ProxyID)
		}
		skip = busy
	}
	if !slotOK {
		// 号已经挑好了，只是拿不到出口（429 / proxy_unavailable）：记上这个号。账号是 0 的
		// 失败记录在面板上显示成「匿名」，没开匿名优先的人会以为请求走了匿名（#138）。
		if acct != nil {
			cookieID, cookieLabel = acct.ID, accountDisplayName(acct)
		}
		return attrib(slotErr)
	}
	picked = p
	// 严格绑定下取 XSRF 换号时会连出口一起换（见下面挑号循环），所以按退出时的 picked 释放。
	defer func() { releaseSlot(picked.ID) }() // picked.ID=0 表示直连 slot

	// picked.URL 为空 = 直连 slot。代理只有代理池一个入口，没有别的兜底出口了
	// （原来那个「静态代理」字段已并进池子，见 seedProxiesFromConfig）。
	proxyURL := picked.URL
	pickedOK := picked.ID > 0 // 是否真用了代理池里的代理

	// 取 XSRF token。一个 cookie 失效不该让整个请求失败：当前号取不到就换下一个，
	// 最多试 maxCookieTries 个。不这么做的话，池子里 2 个号坏 1 个就会让大约一半
	// 请求挂掉，而每次失败看起来都像上游的问题，用户只会觉得"成功率莫名很低"。
	//
	// 默认换号**不换出口**：出口已经按第一个号的绑定选定了，同一个请求里再换出口没道理。
	// 严格绑定例外：绑在别的出口上的号不能借用这个出口，它自己的出口有空位就连号带出口
	// 一起换；否则三个号各绑一个出口时，第一个号的出口一断，整个请求一个号都换不了（#132）。
	cookieStr, sapisid, xsrfToken := "", "", ""
	authUser := 0 // 最终用上的那个号的账号序号（/u/N），匿名为 0
	var lastCookieErr error
	tried := map[int64]bool{}
	// 每个号只给一次「轮转后重试」的机会，避免在一个请求里反复打 accounts.google.com
	rotatedOnce := map[int64]bool{}
	for acct != nil && len(tried) < maxCookieTries {
		tried[acct.ID] = true
		// 归属先记上：这一轮失败了也留痕，面板上看得出是哪个号在坏
		cookieID, cookieLabel = acct.ID, accountDisplayName(acct)
		tok, err := getXSRF(acct.Cookie, acct.AuthUser, proxyURL)
		if err == nil {
			cookieStr, sapisid, xsrfToken = acct.Cookie, extractSAPISID(acct.Cookie), tok
			authUser = acct.AuthUser
			// 只在「还没绑过」或「绑的出口已经没了」时写绑定。
			//
			// 绝不因为"这次走的是别的出口"就覆盖：出口是按**本次第一个挑中的号**
			// 的绑定选的，而挑号会换（新加的号 last_used_at=0 排在最前，撞上坏号
			// 就会换）。拿别人的出口覆盖当前号的绑定，等于每次撞上坏号就把好号的
			// 粘性打散一次 —— 实测就是这么散掉的。
			if acct.ProxyID == 0 || !proxyUsableByID(acct.ProxyID) {
				bindAccountProxy(acct.ID, picked.ID)
			}
			break
		}
		// 取不到 SNlM0e 基本等于这个 cookie 已失效（页面把我们当匿名用户了）。
		// 换号之前先给它一次机会：强制轮转一次再重取。
		//
		// 轮转会换发 __Secure-1PSIDTS（约 30 分钟过期的那张票）并合并 *SIDCC。
		// 只是票过期、持久身份还在的号，这一步能救回来；救不回来再换号。
		// 只试一次，且只在这一轮。
		if !rotatedOnce[acct.ID] {
			rotatedOnce[acct.ID] = true
			if _, _, rerr := rotateAccount(*acct); rerr == nil {
				if fresh := accountByID(acct.ID); fresh != nil {
					if tok2, err2 := getXSRF(fresh.Cookie, fresh.AuthUser, proxyURL); err2 == nil {
						logf("[cookie] 账号 #%d 轮转后恢复可用", acct.ID)
						acct = fresh
						cookieStr, sapisid, xsrfToken = fresh.Cookie, extractSAPISID(fresh.Cookie), tok2
						authUser = fresh.AuthUser
						if fresh.ProxyID == 0 || !proxyUsableByID(fresh.ProxyID) {
							bindAccountProxy(fresh.ID, picked.ID)
						}
						break
					}
				}
			}
		}
		// 救不回来：是 cookie 的错就记一次失败，让面板上看得出是哪个号该换了；
		// 断网、出口被拦不记（见 xsrfErrBlamesCookie）。然后换下一个。
		markXSRFFailure(acct.ID, err)
		if pickedOK && xsrfErrBlamesExit(err) {
			recordProxyResult(picked.ID, false, err.Error())
		}
		lastCookieErr = err
		logf("[cookie] 账号 #%d 不可用，换下一个：%v", acct.ID, err)
		if mc.PinAccountID > 0 {
			acct = nil // pinned: never switch to another account mid-conversation
			continue
		}
		next := map[int64]bool{}
		for id := range skip {
			next[id] = true
		}
		for id := range tried {
			next[id] = true
		}
		// 严格绑定：绑在别的出口上的号不能借用当前出口，要用就得拿到它自己出口的 slot，
		// 拿不到（满了 / 冷却中）就跳过。这个判断放进挑号里，跳过的号不会被记成刚用过
		// （见 pickCookieAccountWhere）。取不到时返回 nil，循环自然结束。
		var moved Proxy
		movedOK := false
		acct, _ = pickCookieAccountWhere(next, func(a *CookieAccount) bool {
			if !strictBoundElsewhere(a, picked.ID) {
				return true
			}
			p2, ok, _ := acquireSlot(a.ProxyID)
			if ok {
				moved, movedOK = p2, true
			}
			return ok
		})
		if movedOK {
			logf("[cookie] 严格绑定：换号 #%d，出口跟着换成 %s", acct.ID, moved.Name)
			releaseSlot(picked.ID)
			picked = moved
			proxyURL = picked.URL
			pickedOK = picked.ID > 0
		}
	}
	if lastCookieErr != nil && cookieStr == "" {
		if mc.PinAccountID > 0 {
			return attrib(&pinnedAccountError{ID: mc.PinAccountID, Err: lastCookieErr})
		}
		if !rtCfg().FallbackAnon {
			// 默认报错而不是降级：cookie 失效后上游不会拒绝，只是把你当匿名用户，
			// 纯文本请求照样 200 —— 于是 3.1 Pro 被静默降级成 3.5 Flash-Lite、
			// 思考链消失，客户端完全看不出来。宁可明确失败也不给假的成功。
			//
			// 最后一个号是栽在出口上（抓 /app 断网、被拦，见 xsrfErrBlamesExit）时别让人去查 cookie：
			// #132 的提示叫人「到 Cookie 池检测」，实际是号绑的代理断了。
			if xsrfErrBlamesExit(lastCookieErr) {
				hint := "本机直连就连不上，检查网络或配置代理"
				if pickedOK {
					hint = fmt.Sprintf("到面板「代理池」用「测试」检查出口 %s，或在「Cookie 池」给号换绑出口", picked.Name)
				}
				return attrib(fmt.Errorf("cookie 池里 %d 个账号抓 /app 都失败（最后一个：%w）；像是出口的问题，不是 cookie：%s",
					len(tried), lastCookieErr, hint))
			}
			return attrib(fmt.Errorf("cookie 池里 %d 个账号都不可用（最后一个：%w）；"+
				"到面板「Cookie 池」用「检测」按钮逐个排查，或打开 fallback_anon 降级匿名",
				len(tried), lastCookieErr))
		}
		logf("[cookie] 试过的 %d 个账号都不可用，本次降级匿名（能力会退化到匿名档）", len(tried))
		cookieID, cookieLabel = 0, ""
	}

	// endpoint 要等号和出口都定下来才能拼：
	//   - 路径带 /u/N 才落到第 N 个号，而上面的循环可能换了号（序号跟着变）
	//   - currentBL 可能顺手踢一次后台抓取，那个抓取必须跟正式请求走同一个出口，
	//     否则配了代理池也会从本机 IP 漏一次
	reqid := time.Now().Unix() % 1000000
	endpoint := fmt.Sprintf(
		"%s/_/BardChatUi/data/assistant.lamda.BardFrontendService/StreamGenerate?bl=%s&hl=en&_reqid=%d&rt=c",
		geminiBase(authUser), currentBL(proxyURL), reqid,
	)

	// 附件上传与超长 prompt 转附件都要 cookie，且必须走跟正式请求同一个号、同一个出口，
	// 所以排在这里；同时有多个附件或需要附带 message.txt 时并发上传并保持原有顺序。
	budget := inlinePromptBudget(rtCfg().MaxPromptBytes)
	if len(pending) > 0 && cookieStr == "" {
		return attrib(fmt.Errorf("attachment input needs a Google account cookie: " +
			"anonymous uploads succeed but referencing them in a conversation is " +
			"rejected upstream. Add a cookie in the admin panel (Cookie pool)"))
	}
	// 档位决定长对话怎么发（见 routePrompt），后面补防挂槽也要用。超长的在上传任何东西之前就报错。
	tier := 0
	if cookieStr != "" {
		tier = accountTier(cookieStr, sapisid, xsrfToken, proxyURL, authUser)
		noteAccountTier(cookieID, tier)
	}
	needCtxFile, limitErr := routePrompt(prompt, rtCfg().MaxPromptBytes, cookieStr != "", tier)
	if limitErr != nil {
		return attrib(limitErr)
	}

	var (
		pendingRefs []fileRef
		pendingErr  error
		ctxPrompt   string
		ctxFiles    []fileRef
		ctxUsed     bool
		ctxErr      error
	)
	if len(pending) > 0 && needCtxFile {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			pendingRefs, pendingErr = uploadPendingBatch(cookieStr, authUser, proxyURL, pending)
		}()
		go func() {
			defer wg.Done()
			ctxPrompt, ctxFiles, ctxUsed, ctxErr = prepareContextFile(prompt, latest, budget, cookieStr, authUser, proxyURL)
		}()
		wg.Wait()
	} else {
		if len(pending) > 0 {
			pendingRefs, pendingErr = uploadPendingBatch(cookieStr, authUser, proxyURL, pending)
		}
		if pendingErr == nil && needCtxFile {
			ctxPrompt, ctxFiles, ctxUsed, ctxErr = prepareContextFile(prompt, latest, budget, cookieStr, authUser, proxyURL)
		}
	}
	if pendingErr != nil {
		return attrib(pendingErr)
	}
	if len(pendingRefs) > 0 {
		nImg, nVid, nAudio, nFile := 0, 0, 0, 0
		for _, u := range pendingRefs {
			switch {
			case u.Kind == 1:
				nImg++
			case u.Kind == 2:
				nVid++
			case strings.HasPrefix(u.Mime, "audio/"):
				nAudio++
			default:
				nFile++
			}
		}
		files = append(files, pendingRefs...)
		logf("[attachments] 上传了 %d 张图 / %d 个视频 / %d 个音频 / %d 个文件", nImg, nVid, nAudio, nFile)
	}
	if ctxErr != nil {
		return attrib(ctxErr)
	}
	if ctxUsed {
		prompt = ctxPrompt
		files = append(files, ctxFiles...)
	}
	if mc.ToolOption == toolOptionGIF {
		prompt = gifPrompt(prompt)
	}
	inner := make([]interface{}, innerSlots)
	if len(files) > 0 {
		// 形状逐字取自浏览器抓包：
		//   [[[路径, 类型, null, mime], "文件名", null×6, [0]], …]
		// 类型位是 1=图片 / 2=视频 / 3=普通文件 / 4=音频。
		refs := make([]interface{}, 0, len(files))
		for _, f := range files {
			kind := f.Kind
			if kind == 0 {
				kind = 3
			}
			mime := f.Mime
			if mime == "" {
				mime = "text/plain"
			}
			refs = append(refs, []interface{}{
				[]interface{}{f.Ref, kind, nil, mime}, f.Name,
				nil, nil, nil, nil, nil, nil,
				[]interface{}{0},
			})
		}
		inner[0] = []interface{}{prompt, 0, nil, refs, nil, nil, 0}
	} else {
		inner[0] = []interface{}{prompt, 0, nil, nil, nil, nil, 0}
	}
	inner[1] = []interface{}{"en"}
	inner[2] = []interface{}{"", "", "", nil, nil, nil, nil, nil, nil, ""}
	inner[6] = []interface{}{0}
	inner[7] = 1
	inner[10] = 1
	inner[11] = 0
	// 会话内轮次索引；我们每次都是新会话，恒为 0。
	inner[17] = []interface{}{[]interface{}{0}}
	if mc.Cont != nil {
		// Continue an existing conversation: [cid, rid, rcid, null×6, tok26] + turn index
		// (same shape as conversation.go's multi-turn path).
		inner[2] = []interface{}{mc.Cont.CID, mc.Cont.RID, mc.Cont.RCID, nil, nil, nil, nil, nil, nil, ""}
		inner[17] = []interface{}{[]interface{}{mc.Cont.Turn}}
	}
	inner[18] = 0
	inner[27] = 1
	inner[30] = []interface{}{4}
	// 抓包里浏览器三种场景（有 cookie / 无 cookie / 扩展思考）全是 [1]。
	// 我们原来写 [2]，是早期抄来的值、协议层已被证伪。含义仍未知，
	// 匿名两个值都能通，但没有理由继续偏离浏览器。
	inner[41] = []interface{}{1}
	// 临时对话（#34）：inner[45]=1 让这条不进账号的会话列表、不入训练。只在有登录
	// cookie 时发——匿名本就不落账号，发了也没意义且没验过。multi_turn 开着时
	// temporaryChatEligible 直接为假（两者冲突，见那里）。视频、音乐不发，见 temporaryChatFor。
	tempChat := temporaryChatFor(mc) && cookieStr != ""
	if tempChat {
		inner[45] = 1
	}
	inner[53] = 0
	reqUUID := uuid.NewString()
	inner[59] = reqUUID
	inner[61] = []interface{}{}
	inner[68] = 1
	mode := mc.wireMode(cookieStr != "")
	inner[79] = mode
	tw := mc.thinkWire()
	inner[80] = tw
	inner[91] = 0
	inner[96] = 0
	if tw != thinkingNormal {
		inner[96] = 1
	}
	applyNoHangSlots(inner, mc.Mode, cookieStr != "", tier, tw)
	// 媒体工具开关。填了服务端就换后端模型出图/出乐（响应里带产物引用，字节要另取）。
	if mc.Tool > 0 {
		inner[49] = mc.Tool
	}
	// 带 49=40 时 inner[45] 临时对话不生效（2026-11-30 Ultra 号：49=40 成功 16 次，会话列表多出 16 条；
	// 不带 49 的成功请求一条没留），自动删会话不能再以「临时对话开着」为由跳过。
	tempChatHolds := tempChat && inner[49] != 40
	// 视频还要在 inner[55] 指定画幅比例：[[16]]=16:9，[[17]]=9:16（抓包）。
	if mc.Tool == toolVideo {
		aspect := 16
		if mc.VideoAspect == 17 {
			aspect = 17
		}
		inner[55] = []interface{}{[]interface{}{aspect}}
	} else if mc.ToolOption > 0 {
		inner[55] = []interface{}{[]interface{}{mc.ToolOption}}
	}

	innerJSON, err := json.Marshal(inner)
	if err != nil {
		return nil, err
	}
	outer := []interface{}{nil, string(innerJSON)}
	outerJSON, err := json.Marshal(outer)
	if err != nil {
		return nil, err
	}

	// 带 cookie 时必须多发一个表单字段 at（XSRF token），否则上游直接 400。
	// 匿名请求不需要，getXSRF 对空 cookie 返回空串。见 xsrf.go。
	buildBody := func(at string) string {
		form := url.Values{}
		form.Set("f.req", string(outerJSON))
		if at != "" {
			form.Set("at", at)
		}
		return form.Encode()
	}

	body := buildBody(xsrfToken)

	// 抓包里 header 下标 16 和 inner[59] 是两个不同的 uuid，各生成各的。
	modelHeader := buildModelHeader(mc.HexID, mode, mc.thinkWire(), uuid.NewString())
	sessionHeader := fmt.Sprintf(`["%s",1]`, reqUUID)

	geminiHeaders := buildGeminiHeaders(cookieStr, sapisid, mc.HexID)
	setAuthUserHeaders(geminiHeaders, authUser)
	geminiHeaders["x-goog-ext-525001261-jspb"] = modelHeader
	geminiHeaders["x-goog-ext-525005358-jspb"] = sessionHeader
	var lastErr error
	// 最后一次拿到的 HTTP 状态码，0 表示网络层就失败了没拿到响应。
	// cookie 健康度只认 401/403，别的状态不算 cookie 的错，见 markCookieByStatus。
	lastStatus := 0
	xsrfRetried := false // XSRF 自愈只做一次，避免死循环
	t0 := time.Now()

	tracker := &deltaTracker{}
	rtracker := &deltaTracker{}
	strictCheck := strictLineCheck(mc, func() int64 { return cookieID })
	var lineCB func(string) error
	if onDelta != nil || onReasoning != nil || strictCheck != nil {
		lineCB = func(line string) error {
			if strictCheck != nil {
				if err := strictCheck(line); err != nil {
					return err
				}
			}
			// 出错话术在吐给客户端之前拦下，中断读取走下面的重试。
			if failureReplyInLine(line) {
				return errUpstreamFailureReply
			}
			// 思考链先推完才轮到正文，所以先处理它，客户端拿到的顺序才对。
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

	// 新协议（#43）：同一个 inner，只换传输层；返回的 raw 已包成老格式，下面的判断原样适用。
	useWC := rtCfg().WebChannel
	wcReq := wcRequest{
		Inner: wcInnerWithoutPrompt(inner), Prompt: prompt,
		HexID: mc.HexID, Mode: mode, Think: mc.thinkWire(),
		Cookie: cookieStr, SAPISID: sapisid, AuthUser: authUser,
	}
	for attempt := 0; attempt < rtCfg().RetryAttempts; attempt++ {
		var statusCode int
		var raw []byte
		var ttfb int64
		var setCookie []string
		var err error
		if useWC {
			wcReq.Cookie = cookieStr
			statusCode, raw, ttfb, setCookie, err = doWebChannelRequest(wcReq, proxyURL, lineCB)
		} else {
			statusCode, raw, ttfb, setCookie, err = doGeminiRequest(endpoint, body, geminiHeaders, proxyURL, lineCB)
		}
		if len(setCookie) > 0 && cookieID > 0 {
			if merged := mergeSetCookie(cookieStr, setCookie); merged != cookieStr {
				cookieStr = merged
				updateAccountCookie(cookieID, merged)
			}
		}
		// 降级不是出口或 cookie 的错，也不该重试：同一个号再发一次还是降级。
		var mde *ModelDowngradedError
		if errors.As(err, &mde) {
			res, _ := attrib(nil)
			res.UpstreamModel = mde.Reported
			res.TotalMs = time.Since(t0).Milliseconds()
			// 带上已发出的部分：调用方据此判断还能不能换号重来
			res.Emitted, res.EmittedReasoning = tracker.emitted, rtracker.emitted
			return res, err
		}
		if err != nil {
			lastErr = err
			// 出错话术不记进代理健康度：匿名直连也一样出，跟出口无关，算进去会误熔断。
			// 空闲超时同理不记：首字节已经到了（出口通的），是上游开流后自己卡住，不是出口的锅。
			if pickedOK && !errors.Is(err, errUpstreamFailureReply) && !errors.Is(err, errIdleTimeout) {
				recordProxyResult(picked.ID, false, err.Error())
			}
			// 已经往客户端吐过内容就不能重试，否则会重复（思考链也算吐过）。
			if tracker.emitted != "" || rtracker.emitted != "" {
				break
			}
			if !retryAfterTimeout(err) {
				logf("上游超时，retry_on_timeout 关着，不再重试: %v", err)
				break
			}
			if attempt < rtCfg().RetryAttempts-1 {
				logf("retry %d/%d: %v", attempt+1, rtCfg().RetryAttempts, err)
				time.Sleep(time.Duration(rtCfg().RetryDelaySec) * time.Second)
			}
			continue
		}
		if statusCode != 200 {
			// token 过期时上游回 400 + xsrf。作废缓存重取一次再打，
			// 这种自愈不算进重试预算，否则一次过期就吃掉全部重试。
			if statusCode == 400 && isXSRFError(string(raw)) && cookieStr != "" && !xsrfRetried {
				xsrfRetried = true
				invalidateXSRF(cookieStr)
				if tok, e := getXSRF(cookieStr, authUser, proxyURL); e == nil {
					xsrfToken = tok
					body = buildBody(tok)
					geminiHeaders = buildGeminiHeaders(cookieStr, sapisid, mc.HexID)
					setAuthUserHeaders(geminiHeaders, authUser)
					geminiHeaders["x-goog-ext-525001261-jspb"] = modelHeader
					geminiHeaders["x-goog-ext-525005358-jspb"] = sessionHeader
					attempt--
					continue
				}
			}
			lastErr = fmt.Errorf("upstream HTTP %d: %s", statusCode, truncate(string(raw), 200))
			lastStatus = statusCode
			if pickedOK {
				recordProxyResult(picked.ID, false, lastErr.Error())
			}
			if tracker.emitted != "" || rtracker.emitted != "" {
				break
			}
			if attempt < rtCfg().RetryAttempts-1 {
				time.Sleep(time.Duration(rtCfg().RetryDelaySec) * time.Second)
			}
			continue
		}
		// HTTP 200 但一个内容帧都没有 —— 上游的瞬时拒绝（响应里那个 1155）。
		// 它不是限流：干净 IP 间隔 1s 连打 15 次全过、同 IP 并发 10 共 18 次全过、
		// 打了 60+ 次的 IP 之后照样成功，没有可预测阈值，同样的请求有时成功有时失败。
		// 重发一次通常就好，所以必须纳入重试——不然一次抖动就变成客户端可见的 502。
		//
		// 判据是**有没有内容帧**，不是 BardErrorInfo：正常响应的结束帧里也带错误码
		// （1096 = 会话未持久化），拿它判错会把每个正常响应都判成失败。
		// Video: Gemini now acks with a keyed-object frame ({"7":["I'm generating your
		// video…",["video_generation",…]]}) that has no inner[4] text, so hasContentFrame
		// says "empty" — but the job is already queued upstream. Retrying here generates
		// one extra video per attempt (burning daily quota). Once a conversation id
		// exists, treat it as accepted and let fetchMediaArtifacts poll hNvQHb.
		if !hasContentFrame(string(raw)) && !videoAccepted(mc.Tool, string(raw)) && !gifAccepted(mc.Tool, string(raw)) {
			if hasBardError(string(raw), 1061) {
				lastErr = errAccountNoGemini
				logf("账号 #%d 回 1061（Gemini 对这个号不可用），不重试", cookieID)
				break
			}
			// 不是出口的问题，不记代理健康度
			if upstreamRejectedTooLarge(string(raw), len(prompt)) {
				logf("上游嫌请求太大直接拒了（正文 %d 字节），不重试", len(prompt))
				lastErr = &PromptTooLongError{Bytes: len(prompt), HasCookie: cookieStr != "", Kind: limitUpstreamRejected}
				break
			}
			lastErr = fmt.Errorf("upstream returned no content frame (raw %d bytes)", len(raw))
			if pickedOK {
				// 记进代理健康度：1155 跟出口质量强相关（干净出口 60+ 次 0 发生，
				// 脏出口一天约 9 次），连续踩中说明这个出口该歇了。
				recordProxyResult(picked.ID, false, lastErr.Error())
			}
			if tracker.emitted != "" || rtracker.emitted != "" {
				break
			}
			if attempt < rtCfg().RetryAttempts-1 {
				logf("retry %d/%d: 空响应（无内容帧，%d 字节）", attempt+1, rtCfg().RetryAttempts, len(raw))
				time.Sleep(time.Duration(rtCfg().RetryDelaySec) * time.Second)
			}
			continue
		}
		// 非流式没有 lineCB，在这里补判出错话术。重试跟空响应同理：重发通常就好。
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
		if pickedOK {
			recordProxyResult(picked.ID, true, "")
		}
		markCookieByStatus(cookieID, 200, "")
		result := &StreamResult{
			Emitted:          tracker.emitted,
			EmittedReasoning: rtracker.emitted,
			Raw:              string(raw),
			Reasoning:        extractReasoning(string(raw)),
			UpstreamModel:    extractUpstreamModel(string(raw)),
			ProxyID:          picked.ID,
			ProxyName:        picked.Name,
			AccountID:        cookieID,
			AccountLabel:     cookieLabel,
			TTFBMs:           ttfb,
			TotalMs:          time.Since(t0).Milliseconds(),
		}
		// 媒体模型：生成的产物字节不在这条响应里，要用同一套 cookie / 出口再走一遍
		// hNvQHb + 下载 host 取回。取不到就记 MediaErr，让上层报错而不是返回半成品。
		// 生图被拒时没有图可取，跳过取回（否则白轮询 hNvQHb 十几秒），由 mediaReply 返回正文。
		if (mc.Tool == toolImage && (imageGenStarted(string(raw)) || gifJobQueued(string(raw)))) || mc.Tool == toolMusic || mc.Tool == toolVideo {
			mime := "image/png"
			switch mc.Tool {
			case toolMusic:
				mime = "audio/mpeg"
			case toolVideo:
				mime = "video/mp4"
			}
			cid, rid, _, _ := parseConvIDs(string(raw))
			if cid == "" {
				cid = extractConversationID(string(raw))
			}
			result.ConvCID, result.ConvRID = cid, rid
			var arts []MediaArtifact
			var rcid string
			aerr := gifBlockedByTempChat(mc.Tool, tempChatHolds, string(raw))
			if aerr == nil {
				arts, rcid, aerr = fetchMediaArtifacts(
					mc.Tool, string(raw), cid, rid,
					cookieStr, sapisid, xsrfToken, proxyURL, mime, authUser)
			}
			result.ConvRCID = rcid
			if aerr != nil {
				logf("[media] 取回产物失败: %v", aerr)
				result.MediaErr = aerr
			} else {
				result.Artifacts = arts
				logf("[media] 取回 %d 份产物", len(arts))
			}
		}
		fetchUnrequestedMedia(mc, result, cookieStr, sapisid, xsrfToken, proxyURL, authUser)
		// #19 自动删会话：出完结果把 gemini.google.com 上留下的这条会话删掉，避免
		// 用户账号里堆一堆。只登录态能删（要 XSRF），异步 best-effort，不影响响应。
		//
		// 临时对话（#34）生效时跳过：那条压根没进会话列表，删它是多发一次 RPC 删空气。
		// 这正是临时对话比 create-then-delete 省的那一次出站请求。
		//
		// 开了临时对话却被 49=40 废掉、或因视频/音乐没发临时对话时也删：用户要的是「不留会话」，
		// 没开 auto_delete 也照删。这里在取回产物之后，删了不影响下载。
		if (rtCfg().AutoDeleteConversation || temporaryChatEligible()) && !tempChatHolds && cookieStr != "" && xsrfToken != "" {
			if cid := extractConversationID(string(raw)); cid != "" {
				go deleteConversation(cid, cookieStr, sapisid, xsrfToken, proxyURL, authUser)
			}
		}
		return result, nil
	}
	if lastErr != nil {
		markCookieByStatus(cookieID, lastStatus, lastErr.Error())
	}
	return attrib(lastErr)
}

// upstreamModelRe 匹配响应帧里服务端自报的模型显示名（帧的 [42] 位）。
// 形如 ...,"fbb127bbb056c959",null,null,"3.6 Flash",true,...
var upstreamModelRe = regexp.MustCompile(`\\"[0-9a-f]{16}\\",null,null,\\"([^"\\]{1,40})\\"`)

// extractUpstreamModel 取服务端实际使用的模型名，取不到返回空串。
func extractUpstreamModel(raw string) string {
	m := upstreamModelRe.FindAllStringSubmatch(raw, -1)
	if len(m) == 0 {
		return ""
	}
	return m[len(m)-1][1]
}

// buildModelHeader 拼 x-goog-ext-525001261-jspb，形状逐槽取自抓包：
//
//	[1,null,null,null,"<hex>",null,null,0,[4,5,6,8],null,null,1,null,null,<mode>,<think>,"<uuid>"]
//	下标                4                8                          14      15       16
//
// 下标 14 跟 inner[79] 同值、下标 15 跟 inner[80] 同值 —— 模型和思考模式在 header 和
// payload 里各存一份。**服务端认的是 header**：只填 inner[80]=2 而 header 留最小形式，
// 三个模型实测思考链全是 0 字符；这跟模型选择本身"header 压过 inner[79]"是同一个规律。
//
// 下标 16 是**另一个** uuid，跟 inner[59] 不是一个值 —— 跟 inner[59] 同值的是
// x-goog-ext-525005358-jspb。两份抓包都是这个规律，别图省事复用同一个。
//
// uuid 留空时退回最小形式（匿名路径不需要这些槽位，少发一截更省事）。
func buildModelHeader(hexID string, mode, think int, uuid string) string {
	if uuid == "" {
		return fmt.Sprintf(`[1,null,null,null,"%s"]`, hexID)
	}
	return fmt.Sprintf(
		`[1,null,null,null,"%s",null,null,0,[4,5,6,8],null,null,1,null,null,%d,%d,"%s"]`,
		hexID, mode, think, uuid)
}

// buildGeminiHeaders 准备 StreamGenerate 必需的应用层 header。
// hexID 决定服务端用哪个模型；留空则服务端一律回落到 3.5 Flash-Lite。
func buildGeminiHeaders(cookieStr, sapisid, hexID string) map[string]string {
	h := map[string]string{
		"Accept":          "*/*",
		"Accept-Language": "en-US,en;q=0.9",
		"Content-Type":    "application/x-www-form-urlencoded;charset=UTF-8",
		"Origin":          "https://gemini.google.com",
		"Referer":         "https://gemini.google.com/app",
		"X-Same-Domain":   "1",
		"X-Goog-AuthUser": "0",
		// 这两个浏览器每次都发，值是固定的。
		"x-goog-ext-73010989-jspb": "[0]",
		"x-goog-ext-73010990-jspb": "[0,0,0]",
	}
	if hexID != "" {
		h["x-goog-ext-525001261-jspb"] = buildModelHeader(hexID, 0, 0, "")
	}
	if cookieStr != "" {
		h["Cookie"] = cookieStr
	}
	if sapisid != "" {
		h["Authorization"] = makeSAPISIDHash(sapisid)
	}
	return h
}

// setAuthUserHeaders 把请求头对齐到第 authuser 个号：Referer 换成 /u/N/app，
// X-Goog-AuthUser 写 N。选号靠的是请求路径（见 geminiBase），这个头实测被忽略，
// 写成 N 只是不让它跟路径自相矛盾。authuser=0 时保持原样。
func setAuthUserHeaders(h map[string]string, authuser int) {
	if authuser <= 0 {
		return
	}
	h["Referer"] = geminiBase(authuser) + "/app"
	h["X-Goog-AuthUser"] = strconv.Itoa(authuser)
}

// doGeminiRequest 发一次请求到 endpoint。proxyURL 非空走 stdlib（支持 socks5/http），
// 空走 tls-client（chrome146 真指纹）。返回 (HTTP status, body bytes, err)。
// 返回值多了 setCookie：服务端几乎每个响应都在刷新 SIDCC / __Secure-1PSIDCC /
// __Secure-3PSIDCC，浏览器收下再带回去。一直发旧值的客户端会被判定为过期会话，
// 实测号活一两小时就失效 —— 所以这些必须收下来并写回账号。
func doGeminiRequest(endpoint, body string, headers map[string]string, proxyURL string,
	onLine func(string) error) (int, []byte, int64, []string, error) {
	sendAt := time.Now()
	idle := time.Duration(rtCfg().StreamIdleTimeoutSec) * time.Second
	if proxyURL != "" {
		// 走 stdlib 的 http.ProxyURL，已知能过 socks5/socks5h。
		req, err := http.NewRequest("POST", endpoint, strings.NewReader(body))
		if err != nil {
			return 0, nil, 0, nil, err
		}
		applyChromeHeaders(req)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		client := getStdlibClient(proxyURL)
		resp, err := client.Do(req)
		if err != nil {
			return 0, nil, 0, nil, err
		}
		defer resp.Body.Close()
		raw, ttfb, err := readBodyWithIdle(resp.Body, onLine, sendAt, idle)
		if err != nil {
			return resp.StatusCode, nil, ttfb, resp.Header.Values("Set-Cookie"), err
		}
		return resp.StatusCode, raw, ttfb, resp.Header.Values("Set-Cookie"), nil
	}

	// 直连 → tls-client，保留 chrome146 TLS/HTTP2 真指纹
	req, err := fhttp.NewRequest("POST", endpoint, strings.NewReader(body))
	if err != nil {
		return 0, nil, 0, nil, err
	}
	applyBrowserFHeaders(req)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := getTLSClient()
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, 0, nil, err
	}
	defer resp.Body.Close()
	raw, ttfb, err := readBodyWithIdle(resp.Body, onLine, sendAt, idle)
	if err != nil {
		return resp.StatusCode, nil, ttfb, resp.Header.Values("Set-Cookie"), err
	}
	return resp.StatusCode, raw, ttfb, resp.Header.Values("Set-Cookie"), nil
}

// readBody 读完整个响应体并原样返回；onLine 非 nil 时每读到一行就回调一次，
// 让上层能在上游还没写完时就往客户端转发。onLine 返回错误就停止读取、原样返回
// 这个错误（strict_model 看到降级时用它掐断，不再白等上游把整段生成完）。
//
// 始终走逐行扫描（而不是 onLine==nil 时图省事用 io.ReadAll），因为要拿到
// **第一行到达的时刻**当 TTFB。用 ReadAll 的话读完才返回，测出来的"首字节
// 耗时"实际是完整耗时，跟总耗时永远一样。
//
// start 必须是**请求发出前**的时刻，由调用方传入。放在本函数里取 time.Now()
// 是不对的：那时 client.Do 已经返回、响应头甚至部分 body 都到了，测出来恒为 0。
func readBody(r io.Reader, onLine func(string) error, start time.Time) ([]byte, int64, error) {
	return readBodyActivity(r, onLine, start, nil)
}

// readBodyActivity 同 readBody，但每扫到一行先调一次 onActivity —— 空闲看门狗靠它
// 记"最后一次收到数据的时刻"。onActivity 为 nil 时跟 readBody 完全一样。
func readBodyActivity(r io.Reader, onLine func(string) error, start time.Time, onActivity func()) ([]byte, int64, error) {
	var buf bytes.Buffer
	sc := bufio.NewScanner(io.TeeReader(r, &buf))
	// 单帧可能很大（实测见过 40 万字节的响应），默认 64KB 上限不够。
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	var ttfb int64 = -1
	for sc.Scan() {
		if onActivity != nil {
			onActivity()
		}
		if ttfb < 0 {
			ttfb = time.Since(start).Milliseconds()
		}
		if onLine != nil {
			if err := onLine(sc.Text()); err != nil {
				return buf.Bytes(), ttfb, err
			}
		}
	}
	if ttfb < 0 {
		ttfb = time.Since(start).Milliseconds()
	}
	if err := sc.Err(); err != nil {
		return buf.Bytes(), ttfb, err
	}
	return buf.Bytes(), ttfb, nil
}

// readBodyWithIdle 在 readBody 外面套一个空闲超时看门狗（#81）。
//
// 为什么要：总超时（request_timeout_sec）是整条请求的 deadline。上游"首字节 2 秒就到、
// 之后 200 多秒一个 chunk 都不来"这种挂法落在它射程之外——首字节一到，整体 deadline
// 还远着，请求就那么挂着，客户端只能等到自己超时（#81 实测 254 秒、输出 0）。空闲看门狗
// 盯的是帧与帧之间隔了多久，超过 idle 就 Close 掉 body 打断阻塞的读取。
//
// 掐断后报 errIdleTimeout（瞬时错误、无条件重试）：空闲多半是上游抖动，重发通常就拿到
// 内容，跟空响应 1155 同一套路。idle<=0 时不装看门狗，退回普通 readBody。
//
// 只给老协议（StreamGenerate）用：新协议 processSession 的下行长轮询本来就约 60 秒空闲
// 一次、靠 AID 重连，空闲是正常的，装了会误杀。
func readBodyWithIdle(body io.ReadCloser, onLine func(string) error, start time.Time, idle time.Duration) ([]byte, int64, error) {
	if idle <= 0 {
		return readBody(body, onLine, start)
	}
	var mu sync.Mutex
	last := time.Now()
	fired := false
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := idle / 4
		if tick > time.Second {
			tick = time.Second
		}
		if tick < 50*time.Millisecond {
			tick = 50 * time.Millisecond
		}
		t := time.NewTicker(tick)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case now := <-t.C:
				mu.Lock()
				idleFor := now.Sub(last)
				mu.Unlock()
				if idleFor >= idle {
					mu.Lock()
					fired = true
					mu.Unlock()
					body.Close() // 打断阻塞在 Read 上的 Scan
					return
				}
			}
		}
	}()
	raw, ttfb, err := readBodyActivity(body, onLine, start, func() {
		mu.Lock()
		last = time.Now()
		mu.Unlock()
	})
	close(stop)
	<-done
	mu.Lock()
	f := fired
	mu.Unlock()
	if f {
		// 看门狗 Close 导致的读错误（"use of closed connection"之类）对上层没意义，
		// 统一报成空闲超时。
		return raw, ttfb, errIdleTimeout
	}
	return raw, ttfb, err
}

// reasoningInLine 从单个 wrb.fr 行里取出思考链。
//
// 位置是 inner[4][0][37][0][0]，比正文（inner[4][0][1][0]）深两层。
// 只有 3.1 Pro 会产出，3.6 Flash / Flash-Lite 恒为空。
//
// 时序（实测一次过河谜题）：思考链在头 5 帧里累积到 660 字符，此时正文还是空；
// 从第 6 帧起正文开始增长而思考链冻结不再变。两者都是**累积全文**不是增量，
// 所以流式侧可以直接复用 deltaTracker 的前缀 diff。
func reasoningInLine(line string) string {
	if !strings.Contains(line, `"wrb.fr"`) || len(line) < 200 {
		return ""
	}
	var arr []interface{}
	if err := json.Unmarshal([]byte(line), &arr); err != nil || len(arr) == 0 {
		return ""
	}
	first, ok := arr[0].([]interface{})
	if !ok || len(first) < 3 {
		return ""
	}
	innerStr, ok := first[2].(string)
	if !ok || len(innerStr) < 50 {
		return ""
	}
	var inner []interface{}
	if err := json.Unmarshal([]byte(innerStr), &inner); err != nil || len(inner) <= 4 {
		return ""
	}
	parts, ok := inner[4].([]interface{})
	if !ok || len(parts) == 0 {
		return ""
	}
	p0, ok := parts[0].([]interface{})
	if !ok || len(p0) <= 37 {
		return ""
	}
	lvl1, ok := p0[37].([]interface{})
	if !ok || len(lvl1) == 0 {
		return ""
	}
	lvl2, ok := lvl1[0].([]interface{})
	if !ok || len(lvl2) == 0 {
		return ""
	}
	s, _ := lvl2[0].(string)
	return s
}

// extractReasoning 取整个响应里最长的那段思考链。
// 取最长而不是最后一个：思考链冻结后，后续帧该位置可能缺失或被截短。
//
// 必须跟 extractResponseText 一样过 cleanGeminiText：流式侧 deltaTracker 推的是
// 清洗过的文本，这里不清洗的话两者前缀对不上，收尾补发时会把整段思考链重发一遍
// （实测块顺序变成 R→C→R）。
func extractReasoning(raw string) string {
	best := ""
	for _, line := range strings.Split(raw, "\n") {
		if r := reasoningInLine(line); len(r) > len(best) {
			best = r
		}
	}
	return cleanGeminiText(best)
}

// textsInLine 从单个 wrb.fr 行里取出候选回复文本。
// 上游每帧带的是**累积全文**而不是增量，所以流式转发时要自己做前缀 diff。
func textsInLine(line string) []string {
	if !strings.Contains(line, `"wrb.fr"`) || len(line) < 200 {
		return nil
	}
	var arr []interface{}
	if err := json.Unmarshal([]byte(line), &arr); err != nil || len(arr) == 0 {
		return nil
	}
	first, ok := arr[0].([]interface{})
	if !ok || len(first) < 3 {
		return nil
	}
	innerStr, ok := first[2].(string)
	if !ok || len(innerStr) < 50 {
		return nil
	}
	var inner []interface{}
	if err := json.Unmarshal([]byte(innerStr), &inner); err != nil || len(inner) <= 4 {
		return nil
	}
	parts, ok := inner[4].([]interface{})
	if !ok {
		return nil
	}
	var texts []string
	for _, p := range parts {
		pl, ok := p.([]interface{})
		if !ok || len(pl) < 2 {
			continue
		}
		tl, ok := pl[1].([]interface{})
		if !ok {
			continue
		}
		for _, t := range tl {
			if s, ok := t.(string); ok && s != "" {
				texts = append(texts, s)
			}
		}
	}
	return texts
}

// errUpstreamFailureReply 是上游「出错话术」回复：HTTP 200、有正文，但正文是
// "I seem to be encountering an error" / "Sorry, something went wrong" 这类固定句子，
// 不是模型真回答（#68）。
var errUpstreamFailureReply = errors.New("upstream returned a failure reply (inner[31] set)")

// errAccountNoGemini 是上游回 BardErrorInfo 1061「Gemini isn't available for your account」：
// 0.2 秒回、没有内容帧（#146，Workspace 号带 inner[49]=40 时 100% 出现）。它是账号 + 请求
// 形状决定的，不是瞬时抖动，重发只会原样再来一次，所以不进空响应重试。
var errAccountNoGemini = errors.New("upstream: Gemini isn't available for this account (BardErrorInfo 1061)")

var bardErrorCodeRe = regexp.MustCompile(`BardErrorInfo\\?",\[(\d+)`)

// hasBardError 判断响应里有没有某个 BardErrorInfo 错误码。**只能拿来认具体的码**，不能用
// 「有没有 BardErrorInfo」判失败：正常响应的结束帧也带 1096。
func hasBardError(raw string, code int) bool {
	want := strconv.Itoa(code)
	for _, m := range bardErrorCodeRe.FindAllStringSubmatch(raw, -1) {
		if m[1] == want {
			return true
		}
	}
	return false
}

// errUpstreamTimeout 标记新协议（processSession）等满 request_timeout_sec 的超时；
// 老协议的超时由 http 客户端报出，靠 net.Error.Timeout() 认（见 isUpstreamTimeout）。
var errUpstreamTimeout = errors.New("upstream timeout")

// errIdleTimeout 标记上游开流后长时间不来 chunk、被空闲看门狗掐断（#81，见 readBodyWithIdle）。
// 故意不让 isUpstreamTimeout 认它：空闲是瞬时抖动（跟空响应 1155 同类，重发通常就好），
// 要无条件重试，而不是被 retry_on_timeout=关 一起挡掉（那是给"等满总超时多半还超时"用的）。
var errIdleTimeout = errors.New("upstream idle timeout (no chunk within stream_idle_timeout_sec)")

// isUpstreamTimeout 判断这次失败是不是上游超时（等满 request_timeout_sec 没收完）。
// 两种 http 客户端（stdlib、tls-client 的 fhttp）超时都返回 Timeout()=true 的错误，
// 连接建立超时也算在内：同一次重试仍走同一个出口，重发多半照样超时。
func isUpstreamTimeout(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errUpstreamTimeout) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// retryAfterTimeout 返回超时后还要不要再发（retry_on_timeout，#70）。上游等满
// request_timeout_sec 都没回完时，重发通常还是超时，关掉可省下几轮等待、尽快报错。
func retryAfterTimeout(err error) bool {
	return rtCfg().RetryOnTimeout || !isUpstreamTimeout(err)
}

// failureReplyInLine 判断这一帧是不是上游的出错话术回复。
//
// 判据是 inner[31] 为真（老协议 true、新协议 JSPB 里是 1）。实测（2026-11-05，匿名 +
// Ultra 号、新老协议）6/6 条出错话术都带它，36 条正常回答和 3 条内容政策拒答（"I cannot
// …"）都不带。不按文案匹配：文案至少 4 种、随语言变。这一位在第一个内容帧就有，所以
// 流式也能在吐给客户端之前拦下。
func failureReplyInLine(line string) bool {
	if !strings.Contains(line, `"wrb.fr"`) || len(line) < 200 {
		return false
	}
	var arr []interface{}
	if err := json.Unmarshal([]byte(line), &arr); err != nil || len(arr) == 0 {
		return false
	}
	first, ok := arr[0].([]interface{})
	if !ok || len(first) < 3 {
		return false
	}
	innerStr, ok := first[2].(string)
	if !ok || len(innerStr) < 50 {
		return false
	}
	var inner []interface{}
	if err := json.Unmarshal([]byte(innerStr), &inner); err != nil || len(inner) <= 31 {
		return false
	}
	switch v := inner[31].(type) {
	case bool:
		return v
	case float64:
		return v != 0
	}
	return false
}

func hasFailureReply(raw string) bool {
	for _, line := range strings.Split(raw, "\n") {
		if failureReplyInLine(line) {
			return true
		}
	}
	return false
}

// videoAccepted reports whether a video StreamGenerate response shows the job was
// queued upstream (a conversation was created), even without a text content frame.
func videoAccepted(tool int, raw string) bool {
	return tool == toolVideo && extractConversationID(raw) != ""
}

// gifAccepted：生图请求被上游转成异步动图时（见 gifJobQueued），响应同样只有受理帧、没有正文。
// 当成空响应重试会再排一个动图（2026-12-15 实测重试 3 次，账号里多出 3 条会话、各出一个 GIF），所以跟视频一样放行，
// 由 fetchMediaArtifacts 去轮询成品。
func gifAccepted(tool int, raw string) bool {
	return tool == toolImage && gifJobQueued(raw) && extractConversationID(raw) != ""
}

var errGIFTempChat = errors.New("Gemini turned this image request into an animated GIF, which can't be fetched " +
	"while temporary_chat is on (a temporary conversation's history comes back empty). " +
	"Use the gemini-gif model, or turn off temporary_chat")

// gifBlockedByTempChat：gemini-image 的提示词里要了 GIF，上游转成异步动图，而这次发了临时对话（inner[45]=1
// 且没被 49=40 废掉）。动图成品只在 hNvQHb 里，临时对话的会话历史是空壳，轮询注定落空：2026-12-15 付费号实测
// 等满 180 秒没取到（视频同理，#102）。直接报错，不让客户端空等 3 分钟。gemini-gif 本身不发临时对话，走不到这里。
func gifBlockedByTempChat(tool int, tempChatHolds bool, raw string) error {
	if tool == toolImage && tempChatHolds && gifJobQueued(raw) {
		return errGIFTempChat
	}
	return nil
}

// hasContentFrame 判断响应里到底有没有内容帧。
//
// 故意不复用 extractResponseText：那个会先 cleanGeminiText 掉代码产物，一个纯代码
// 产物的回复在它眼里是空的，但那明明是上游正常出了内容。这里只问"有没有帧"，
// 判断的是链路成没成功，不是内容合不合用。
func hasContentFrame(raw string) bool {
	for _, line := range strings.Split(raw, "\n") {
		if len(textsInLine(line)) > 0 || reasoningInLine(line) != "" {
			return true
		}
	}
	return false
}

// extractResponseText parses StreamGenerate's wrb.fr stream and returns the
// last non-empty text chunk (matches Python extract_response_text behavior).
func extractResponseText(raw string) string {
	var texts []string
	for _, line := range strings.Split(raw, "\n") {
		texts = append(texts, renderedTextsInLine(line, true)...)
	}
	for i := len(texts) - 1; i >= 0; i-- {
		if strings.TrimSpace(texts[i]) != "" {
			cleaned := cleanGeminiText(texts[i])
			if cleaned == "" {
				// 整条回复都是代码执行产物（问数学/算式时模型直接跑代码），清洗后被剥空。
				// 别返回空——那样 callGemini 会当"无内容帧"报 502，用户看到的是调用失败。
				// 回退：只把 ?code_reference/stdout 标记去掉、保留代码和结果，当普通代码块给。
				cleaned = strings.TrimSpace(codeMarkerRe.ReplaceAllString(texts[i], "```$1"))
			}
			return cleaned
		}
	}
	return ""
}

var codeArtifactRe = regexp.MustCompile("(?s)```(?:python|javascript|text)\\?code_(?:reference|stdout)&code_event_index=\\d+\\n.*?```\\n?")

// codeMarkerRe 只匹配代码产物的**开围栏标记**（```python?code_reference&code_event_index=N），
// 用于清洗后为空时的回退：把标记降级成普通 ```python，保留代码/结果不整条清空。
var codeMarkerRe = regexp.MustCompile("```(python|javascript|text)\\?code_(?:reference|stdout)&code_event_index=\\d+")

func cleanGeminiText(text string) string {
	return strings.TrimSpace(stripCiteMarkers(codeArtifactRe.ReplaceAllString(text, "")))
}

// citeMarkerAnyRe 是 citeMarkerRe 去掉行首锚点的版本，在正文里逐处删。
var citeMarkerAnyRe = regexp.MustCompile(`\[cite(?:_start|_end|:[^\]\n]*)\]`)

// stripCiteMarkers 删掉正文里的引用标记 [cite_start] / [cite_end] / [cite: N]（#125）。
// 网页端把它们渲染成来源角标或直接隐藏；读附件、读图的回答里常带，原样转发客户端看到的
// 是裸标记。代码围栏里的不动（那是模型写的代码内容）。
func stripCiteMarkers(text string) string {
	if !strings.Contains(text, "[cite") {
		return text
	}
	lines := strings.Split(text, "\n")
	inFence := false
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			inFence = !inFence
			continue
		}
		if !inFence {
			lines[i] = citeMarkerAnyRe.ReplaceAllString(l, "")
		}
	}
	return strings.Join(lines, "\n")
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// ProbeResult 是 admin 测试接口返回的连通性诊断结果。
type ProbeResult struct {
	OK           bool   `json:"ok"`
	Status       string `json:"status"` // "success" / "blocked_sorry" / "rate_limited" / "upstream_error" / "network_error"
	HTTPCode     int    `json:"http_code"`
	TotalMs      int64  `json:"total_ms"`
	ProxyID      int64  `json:"proxy_id"`
	ProxyName    string `json:"proxy_name"`
	UseDirect    bool   `json:"use_direct"`
	ResponseText string `json:"response_text"` // 截断到 200 字符
	UpstreamSnip string `json:"upstream_snip"` // 上游原始响应前 300 字符
	Diagnostic   string `json:"diagnostic"`    // 中文诊断说明
	Impersonate  string `json:"impersonate"`
}

// probeGemini 直接调 Gemini StreamGenerate（绕过限流），返回详细诊断。
// 不写 db、不消耗限流 slot。
func probeGemini(prompt, proxyURL string) ProbeResult {
	res := ProbeResult{Impersonate: rtCfg().Impersonate}

	inner := make([]interface{}, innerSlots)
	inner[0] = []interface{}{prompt, 0, nil, nil, nil, nil, 0}
	inner[1] = []interface{}{"en"}
	inner[2] = []interface{}{"", "", "", nil, nil, nil, nil, nil, nil, ""}
	inner[6] = []interface{}{0}
	inner[7] = 1
	inner[10] = 1
	inner[11] = 0
	inner[17] = []interface{}{[]interface{}{0}}
	inner[18] = 0
	inner[27] = 1
	inner[30] = []interface{}{4}
	// 抓包里浏览器三种场景（有 cookie / 无 cookie / 扩展思考）全是 [1]。
	// 我们原来写 [2]，是早期抄来的值、协议层已被证伪。含义仍未知，
	// 匿名两个值都能通，但没有理由继续偏离浏览器。
	inner[41] = []interface{}{1}
	inner[53] = 0
	inner[59] = uuid.NewString()
	inner[61] = []interface{}{}
	inner[68] = 1
	probeModel := Models["gemini-3.6-flash"]
	inner[79] = probeModel.Mode

	innerJSON, _ := json.Marshal(inner)
	outer := []interface{}{nil, string(innerJSON)}
	outerJSON, _ := json.Marshal(outer)
	form := url.Values{}
	form.Set("f.req", string(outerJSON))
	body := form.Encode()

	reqid := time.Now().Unix() % 1000000
	endpoint := fmt.Sprintf(
		"https://gemini.google.com/_/BardChatUi/data/assistant.lamda.BardFrontendService/StreamGenerate?bl=%s&hl=en&_reqid=%d&rt=c",
		currentBL(proxyURL), reqid,
	)

	// probe 是旁路探测，不回写 cookie 健康度：它的失败原因跟 cookie 无关。
	// 但 at 必须带——否则挂了 cookie 之后连通性探测会一直报 400，假报故障。
	cookieStr, sapisid := loadCookie()
	if tok, e := getXSRF(cookieStr, 0, proxyURL); e == nil && tok != "" {
		form.Set("at", tok)
		body = form.Encode()
	}
	headers := buildGeminiHeaders(cookieStr, sapisid, probeModel.HexID)

	// 复用主流程同款 client 选择规则:有代理走 stdlib，没代理走 tls-client。
	// 但 probe 需要看 302 的 Location header,所以这里直接发不用 doGeminiRequest。
	var statusCode int
	var raw []byte
	var locHeader string
	var err error

	if proxyURL != "" {
		req, e := http.NewRequest("POST", endpoint, strings.NewReader(body))
		if e != nil {
			res.Status = "network_error"
			res.Diagnostic = "构建请求失败: " + e.Error()
			return res
		}
		applyChromeHeaders(req)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		client := getStdlibClient(proxyURL)
		resp, e := client.Do(req)
		if e != nil {
			res.Status = "network_error"
			res.Diagnostic = "网络层错误（DNS/TCP/TLS 失败）: " + e.Error()
			return res
		}
		defer resp.Body.Close()
		statusCode = resp.StatusCode
		locHeader = resp.Header.Get("Location")
		raw, err = io.ReadAll(resp.Body)
	} else {
		req, e := fhttp.NewRequest("POST", endpoint, strings.NewReader(body))
		if e != nil {
			res.Status = "network_error"
			res.Diagnostic = "构建请求失败: " + e.Error()
			return res
		}
		applyBrowserFHeaders(req)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		client := getTLSClient()
		resp, e := client.Do(req)
		if e != nil {
			res.Status = "network_error"
			res.Diagnostic = "网络层错误（DNS/TCP/TLS 失败）: " + e.Error()
			return res
		}
		defer resp.Body.Close()
		statusCode = resp.StatusCode
		locHeader = resp.Header.Get("Location")
		raw, err = io.ReadAll(resp.Body)
	}
	_ = err
	res.HTTPCode = statusCode
	res.UpstreamSnip = truncate(string(raw), 300)

	switch {
	case statusCode == 302:
		res.Status = "blocked_sorry"
		res.Diagnostic = "IP 被 Google 风控（重定向到 sorry/index）。" +
			"通常 6-24 小时解除，或换 VPN/代理 IP 立即恢复。Location: " + truncate(locHeader, 200)
		return res
	case statusCode == 429:
		res.Status = "rate_limited"
		res.Diagnostic = "Google 直接返回 429 限流。同样是 IP 嫌疑，但风控分支不同（朴素 SDK 路径）。"
		return res
	case statusCode != 200:
		res.Status = "upstream_error"
		res.Diagnostic = fmt.Sprintf("上游返回非 200 (HTTP %d)，可能是协议变更或临时故障。", statusCode)
		return res
	}

	text := extractResponseText(string(raw))
	if text == "" {
		res.Status = "upstream_error"
		res.Diagnostic = "上游 200 但只回了结束帧、没有内容帧，通常是请求被服务端拒绝" +
			"（例如带了不被接受的会话 id 或工具开关），不是帧格式变更。"
		return res
	}

	res.OK = true
	res.Status = "success"
	res.ResponseText = truncate(text, 200)
	res.Diagnostic = "调用成功。延迟 / 内容见上面字段。"
	return res
}
