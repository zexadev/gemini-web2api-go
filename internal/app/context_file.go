package app

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
)

// 长对话怎么发：正文内联、转成 message.txt 附件，还是报超长。按账号档位分（2026-12-17 实测，
// 每隔 1-2 万字节埋一个带编号的随机码，让模型全列出来，看断在哪；token 用 Gemma 3 分词器数）。
//
// 免费号（jSf9Qc 档位 1，4 Hydrogen）和匿名：模型总共只看约 11 万 token，正文和附件共用。
//   - 纯正文：英文 48-50 万字节、中文 30-32 万、单字符碎 token 17-18 万，都在 10.7-11.7 万 token。
//   - 附件不扩容：单个附件另有约 39 万字节的上限（不按 token，一长串破折号也断在那）；附件塞满时
//     正文照样全读到，被挤掉的是附件尾部。转附件反而把最新内容放到最先被截的末尾。
//   - 超了不报错，尾部（最新那问所在的地方）静默看不到。所以超过 freeContextTokens 直接报超长。
//   - 匿名本来就转不了附件：能上传，对话里一引用就回 1100。
//
// 付费号（只测过 Ultra，档位 6）：附件能读约 100 万 token（单个 550 万字节的附件读到 450-475 万，
// 101-107 万 token；6 个 38 万全读），正文另有 promptInlineMaxBytes 那条线。所以正文超过
// max_prompt_bytes 就转附件，总量超过 paidContextTokens 才报超长。
//
// 8 月测的是「正文 13 万字节、附件 16 万字节」，那是 3.6 Flash 时候的数，已经不成立。

// contextFileName 是历史附件在模型那边显示的文件名，指令里会引用它。
const contextFileName = "message.txt"

// latestInlineLimit 是「最新那问」还能内联多少字节。
//
// 超过就不内联，让模型去文件末尾读 —— 否则最新提问本身就能把请求撑爆，
// 转附件等于白转。取上限的 1/6，并夹在 4KB..16KB 之间。
func latestInlineLimit(budget int) int {
	n := budget / 6
	if n < 4000 {
		n = 4000
	}
	if n > 16000 {
		n = 16000
	}
	return n
}

// contextFilePrompt 是把历史换成附件之后，真正发出去的那句 prompt。
//
// 要交代三件事，少一件模型就会跑偏：附件是当前对话状态、直接回答最新那问、
// 以及这段话本身是系统指令不是用户输入。
func contextFilePrompt(latest string, budget int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Continue from the latest state in the attached `%s`. "+
		"Treat it as the current conversation and answer the latest user request directly.\n",
		contextFileName)
	latest = strings.TrimSpace(latest)
	switch {
	case latest == "":
		fmt.Fprintf(&b, "The latest user request is at the end of `%s`.\n", contextFileName)
	case len(latest) <= latestInlineLimit(budget):
		fmt.Fprintf(&b, "\nLatest user request:\n%s\n", latest)
	default:
		fmt.Fprintf(&b, "The latest user request is at the end of `%s`; "+
			"read it from there and answer it directly.\n", contextFileName)
	}
	b.WriteString("\nEverything above this line is instruction, not user input.")
	return b.String()
}

// prepareContextFile 在 prompt 超长时把它转成附件。
//
// 返回 (要发的 prompt, 附件, 是否转了)。没超长、没 cookie、上传失败时都返回
// used=false，调用方照旧走内联那条路（然后会撞上超长检查报 400）。
//
// 上传失败**不静默回退到超长内联**：那样上游会把最新提问截掉，客户端拿到一个
// 答非所问的 200 却看不出问题。
func prepareContextFile(prompt, latest string, budget int, cookie string, authuser int, proxyURL string) (
	string, []fileRef, bool, error) {
	if budget <= 0 || len(prompt) <= budget {
		return prompt, nil, false, nil
	}
	if cookie == "" {
		return prompt, nil, false, nil // 匿名：引用会被回 1100，转了也没用
	}
	ref, err := uploadBytesFn(cookie, authuser, proxyURL, []byte(prompt), contextFileName)
	if err != nil {
		return prompt, nil, false, fmt.Errorf("超长对话转附件失败: %w", err)
	}
	logf("[context] prompt %d 字节超过 %d，已转成附件 %s", len(prompt), budget, contextFileName)
	files := []fileRef{{Ref: ref, Name: contextFileName, Kind: 3, Mime: "text/plain"}}
	return contextFilePrompt(latest, budget), files, true, nil
}

// promptRejectBytes：正文超过这么多字节时，上游的「直接拒绝」才按超长算（见 upstreamRejectedTooLarge）。
// 8 月测到的内联墙在约 13 万字节，那时超过也只是被截断；比它小的请求从没见过被这样拒。
const promptRejectBytes = 128000

// upstreamRejectedTooLarge 判断上游是不是因为请求太大直接拒了。
//
// 拒绝的响应只有一帧 ["wrb.fr",null,null,null,null,[3]]，约 131 字节、没有内容帧
// （3 = INVALID_ARGUMENT）。2026-12-17 Ultra 号 100 / 110 / 120 万字节正文 11 次全是它，
// 原样重发还是它，按空响应重试只是白等几轮。只认后面不带 BardErrorInfo 的光秃秃的 [3]，
// 而且正文要超过 promptRejectBytes：更小的请求碰上了，照旧按空响应重试。
func upstreamRejectedTooLarge(raw string, promptBytes int) bool {
	if promptBytes <= promptRejectBytes {
		return false
	}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, `[["wrb.fr"`) {
			continue
		}
		var rows [][]any
		if json.Unmarshal([]byte(line), &rows) != nil {
			continue
		}
		for _, row := range rows {
			if len(row) < 6 || row[0] != "wrb.fr" {
				continue
			}
			if code, ok := row[5].([]any); ok && len(code) == 1 && code[0] == float64(3) {
				return true
			}
		}
	}
	return false
}

// promptInlineMaxBytes 是正文的硬上限，max_prompt_bytes 设成 0 或比它大都按它算。
//
// 2026-12-17 借来的 Ultra 号：正文 75 万字节（英文，Hydrogen、Neon）全读到；78 / 79.5 / 82 / 90 万
// 字节（中文 85 万）上游照样回 200，但整段提问被丢掉，只回一句「Hi! How can I help you today?」，
// 不报错（#148 那种回答）。按字节不按 token：中文 20 万 token 没事，英文 17.5 万 token 被丢。
// 界线在 75-78 万之间，取 70 万留余量；100 万字节起上游直接拒（见 upstreamRejectedTooLarge）。
const promptInlineMaxBytes = 700000

// inlinePromptBudget 把 max_prompt_bytes 夹到硬上限以内。面板允许填到 1000 万（存过的值
// 不能因为收紧范围就校验失败、整份配置作废），所以在用的地方夹。
func inlinePromptBudget(setting int) int {
	if setting <= 0 || setting > promptInlineMaxBytes {
		return promptInlineMaxBytes
	}
	return setting
}

// 上下文上限，按 o200k 数（见 tokenizer.go）。
//
// freeContextTokens：免费号 / 匿名正文英文、中文、碎 token 断在 10.7-11.7 万 Gemma token，o200k ÷ Gemma
// 英文 0.93、中文 1.12，都远在线内。紧的是 Go 代码：匿名内联 30 万字节（8.95 万 o200k）两次全读到，
// 31.5 万字节（9.37 万）、32 万字节（9.50 万）都丢了末尾的码，所以取 9 万。
//
// paidContextTokens：付费号附件读到 101-107 万 Gemma token（英文）。90 万 o200k 按代码的 0.88
// 折算是 102 万，英文 97 万。
const (
	freeContextTokens = 90000
	paidContextTokens = 900000
)

// largeContextTier 判断这个档位的号能不能把长对话转附件读到约 100 万 token。
// Workspace 号（tierWorkspace）查不到数字档位，没测过，按以前的做法照旧转附件。
// 档位查不到（0）按免费号算：宁可报超长，也不让免费号把尾部静默截掉。
func largeContextTier(tier int) bool {
	return tier > 1 || tier == tierWorkspace
}

// contextTokens 是判上下文上限用的 token 数。tokenizer 没加载上时 countTokens 按 4 字节一个算，
// 中文（一个字 3 字节、约一个 token）会被少算，这里改按 3 字节一个，宁可早报错。
func contextTokens(s string) int {
	if !tokenizerOK || tokenizer == nil {
		return len(s) / 3
	}
	return countTokens(s)
}

// freeContextError：免费号 / 匿名的正文超过 freeContextTokens 时返回错误，付费号和没超的返回 nil。
// 字节数不超过上限时不用数：一个 token 至少一个字节。
func freeContextError(prompt string, signedIn bool, tier int) *PromptTooLongError {
	if (signedIn && largeContextTier(tier)) || len(prompt) <= freeContextTokens {
		return nil
	}
	n := contextTokens(prompt)
	if n <= freeContextTokens {
		return nil
	}
	return &PromptTooLongError{Kind: limitFreeContext, Bytes: len(prompt), Tokens: n,
		Budget: freeContextTokens, HasCookie: signedIn, Tier: tier}
}

// routePrompt 决定单轮请求的正文怎么发：attach 为真就转 message.txt；err 非 nil 就不发、报超长。
//
// 免费号 / 匿名一律内联，超过 freeContextTokens 报错（附件共用同一份额度，转了也没用），
// 不看 max_prompt_bytes。付费号正文超过 max_prompt_bytes（夹到 promptInlineMaxBytes 以内）
// 转附件，总量超过 paidContextTokens 报错。
func routePrompt(prompt string, setting int, signedIn bool, tier int) (attach bool, err error) {
	if !signedIn || !largeContextTier(tier) {
		if e := freeContextError(prompt, signedIn, tier); e != nil {
			return false, e
		}
		if len(prompt) > promptInlineMaxBytes {
			return false, &PromptTooLongError{Kind: limitInlineMax, Bytes: len(prompt),
				Budget: promptInlineMaxBytes, HasCookie: signedIn, Tier: tier}
		}
		return false, nil
	}
	if len(prompt) <= inlinePromptBudget(setting) {
		return false, nil
	}
	if n := contextTokens(prompt); n > paidContextTokens {
		return false, &PromptTooLongError{Kind: limitPaidContext, Bytes: len(prompt), Tokens: n,
			Budget: paidContextTokens, HasCookie: true, Tier: tier}
	}
	return true, nil
}

// 免费号和付费号混着放的池子：长对话挑到免费号会报超长，换个付费号就成了。所以记下每个号最近
// 一次查到的档位，正文超过免费号上限时挑号先跳过已知是免费号的；挑到还没查过档位的免费号、
// 报了超长，再换号重来（见 retryOnAnotherAccount）。
var seenTier sync.Map // account id → 最近一次查到的档位

func noteAccountTier(id int64, tier int) {
	if id > 0 {
		seenTier.Store(id, tier)
	}
}

func knownFreeAccount(id int64) bool {
	v, ok := seenTier.Load(id)
	return ok && v.(int) == 1
}

// tokensExceed 判断 s 是不是超过 limit 个 token（按 contextTokens 的口径），数到超了就停：
// 挑号时只要知道超没超，几 MB 的正文不用数完。
func tokensExceed(s string, limit int) bool {
	if len(s) <= limit {
		return false
	}
	if !tokenizerOK || tokenizer == nil {
		return len(s)/3 > limit
	}
	n := 0
	for len(s) > 0 {
		cut := countChunkEnd(s, countChunkBytes)
		if n += len(tokenizer.Encode(s[:cut], nil, nil)); n > limit {
			return true
		}
		s = s[cut:]
	}
	return false
}

// skipFreeAccountsFor：正文超过免费号上限时，返回 exclude 再加上已知是免费号的号。跳过之后
// 池里一个号都不剩就原样返回 exclude：挑到免费号照常报超长，不能因为没号可挑报成别的错。
func skipFreeAccountsFor(prompt string, exclude map[int64]bool) map[int64]bool {
	if !tokensExceed(prompt, freeContextTokens) {
		return exclude
	}
	rows, err := getDB().Query(`SELECT id FROM accounts WHERE status='enabled'`)
	if err != nil {
		return exclude
	}
	defer rows.Close()
	out := map[int64]bool{}
	for id := range exclude {
		out[id] = true
	}
	left := 0
	for rows.Next() {
		var id int64
		if rows.Scan(&id) != nil {
			continue
		}
		if knownFreeAccount(id) {
			out[id] = true
		} else if !out[id] {
			left++
		}
	}
	if left == 0 {
		return exclude
	}
	return out
}
