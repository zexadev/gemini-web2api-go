package app

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
)

// randHex returns n random hex chars. Equivalent to Python's
// `uuid.uuid4().hex[:n]` — produces a pure hex string of length n.
//
// Note: Go's `uuid.NewString()` returns the dashed 8-4-4-4-12 format,
// so naive slicing like `uuid.NewString()[:12]` would yield 11 hex + 1 dash.
// We sidestep that by drawing fresh random bytes.
func randHex(n int) string {
	b := make([]byte, (n+1)/2)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)[:n]
}

type ToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function ToolCallFunction `json:"function"`
}

type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// messagesToPrompt converts OpenAI messages[] (+ optional tools[]) to a single
// prompt string for Gemini. Tool schemas are embedded as a system instruction
// telling the model to emit ```tool_call``` blocks.
//
// toolChoice 是 OpenAI 的 tool_choice 字段（"none"/"auto"/"required" 或
// {"type":"function","function":{"name":...}}）。上游没有协议层的工具调用，
// 只能把约束写进指令。"required" 尤其必要：实测 Gemini 对自己能回答的问题
// （查天气之类）会直接作答而不调工具，不强制就拿不到 tool_call。
// 返回 (拼好的 prompt, 最新那条用户消息)。
//
// 超长检查不在这里做 —— 挂了 cookie 时超长会转成文本附件，而那要等挑完账号和
// 出口才知道能不能做，所以判断放在 streamGenerate 里。最新那条消息单独返回，
// 转附件时用来内联，好让模型不必去文件里找问题。
func messagesToPrompt(messages []map[string]interface{}, tools []map[string]interface{},
	toolChoice interface{}) (string, string) {
	return buildPrompt(messages, tools, toolChoice), latestUserMessage(messages)
}

// latestUserMessage 取最后一条 user 消息的正文，没有则返回空串。
func latestUserMessage(messages []map[string]interface{}) string {
	for i := len(messages) - 1; i >= 0; i-- {
		role := getStr(messages[i], "role")
		if role == "user" || role == "" {
			if c := strings.TrimSpace(contentToString(messages[i]["content"])); c != "" {
				return c
			}
		}
	}
	return ""
}

func buildPrompt(messages []map[string]interface{}, tools []map[string]interface{},
	toolChoice interface{}) string {
	var parts []string

	toolsInjected := false
	mode, forced := parseToolChoice(toolChoice)
	if len(tools) > 0 && mode != "none" {
		var defs []map[string]interface{}
		for _, tool := range tools {
			fn := tool
			if t, ok := tool["type"].(string); ok && t == "function" {
				if f, ok := tool["function"].(map[string]interface{}); ok {
					fn = f
				}
			}
			name := getStr(fn, "name")
			if forced != "" && name != forced {
				continue // 指定了函数名，其余不进 prompt
			}
			defs = append(defs, map[string]interface{}{
				"name":        name,
				"description": getStr(fn, "description"),
				"parameters":  fn["parameters"],
			})
		}
		if len(defs) > 0 {
			// 紧凑格式：带缩进时几十个工具的定义能多出一倍体积，更容易超过 max_prompt_bytes
			// 被转成附件（#109）。
			defsJSON, _ := json.Marshal(defs)
			rule := "Only use tool_call blocks when needed."
			switch {
			case forced != "":
				rule = fmt.Sprintf(
					"You MUST call the tool %q. Reply with the tool_call block and nothing "+
						"else — do not answer the question yourself, even if you know the answer.",
					forced)
			case mode == "required":
				rule = "You MUST call one of the tools above. Reply with the tool_call block " +
					"and nothing else — do not answer the question yourself, even if you " +
					"know the answer."
			}
			parts = append(parts, fmt.Sprintf(
				"[System instruction]: You have access to tools. "+
					"To call a tool, respond with:\n"+
					"```tool_call\n{\"name\": \"func_name\", \"arguments\": {...}}\n```\n"+
					"%s\n\n"+
					"Available tools:\n%s", rule, string(defsJSON),
			))
			toolsInjected = true
		}
	}

	for _, msg := range messages {
		role := getStr(msg, "role")
		content := contentToString(msg["content"])

		switch role {
		case "system":
			parts = append(parts, "[System instruction]: "+content)
		case "assistant":
			if tcs, ok := msg["tool_calls"].([]interface{}); ok && len(tcs) > 0 {
				var tcStrs []string
				for _, tc := range tcs {
					tcMap, ok := tc.(map[string]interface{})
					if !ok {
						continue
					}
					fn, _ := tcMap["function"].(map[string]interface{})
					name := getStr(fn, "name")
					args := getStr(fn, "arguments")
					if args == "" {
						args = "{}"
					}
					tcStrs = append(tcStrs, fmt.Sprintf(
						"```tool_call\n{\"name\": \"%s\", \"arguments\": %s}\n```",
						name, args,
					))
				}
				parts = append(parts, "[Assistant]: "+content+"\n"+strings.Join(tcStrs, "\n"))
			} else {
				parts = append(parts, "[Assistant]: "+content)
			}
		case "tool":
			parts = append(parts, formatToolResult(getStr(msg, "name"), content))
		default:
			if content != "" {
				parts = append(parts, content)
			}
		}
	}

	// 工具格式指令放在最前，但 agentic 客户端（Codex/rikkahub 等）的开发者提示动辄
	// 40KB，还自带「emit function calls」这种原生工具框架的措辞，压在中间把顶部那条
	// 格式指令冲没了 —— 模型于是要么答「我没有工具」要么答非所问（用户报的「已读乱回」）。
	// 判据：拿 Codex 真实 42KB prompt 原样重放，模型说「无法查看本地文件系统」、不吐围栏；
	// 同一份末尾追加提醒后立刻吐 ```tool_call```。所以末尾再锚一次格式、明确「没有别的
	// 工具通道」，压过客户端的原生框架。
	// 两个进一步判据（弱模型 anon 3.6 Flash、多命令任务、各 4 次）：
	//  ① 只放格式指令、不带示例：0/4 命中，全部退化成写 ```powershell 代码块给用户看；
	//  ② 带一个「用户问 X → 正确回复是这个 tool_call 块」的具体示例：3-4/4 命中。
	// 所以必须给行为化的 few-shot。示例用中性工具名（run_command），实测模型仍用真实
	// 工具名（shell_command）0/4 抄假名 —— 示例教的是「动作」不是名字，故不必按客户端
	// 动态生成 schema。
	// 「没有次数限制」那句（#91）：长提示词 + 多步任务时模型会在第 2-3 步收工，说「tool budget
	// exhausted」之类。提报人在服务端抓了上游原始帧：这句话是上游模型自己写的，我们的 prompt 里
	// 0 处 "budget"，删掉 STOP 那句也照样提前收工（3/3）。所以明确告诉它没有预算。我们自己没复现
	// 出提前收工（12-05 登录号 40 次 0 次），这句有没有用要靠提报人验。
	if toolsInjected {
		parts = append(parts,
			"[System instruction — highest priority]: To run a command or read a file you MUST "+
				"output a ```tool_call``` block — this is the ONLY execution channel. A "+
				"```powershell/```bash/```cmd/```python code block is NOT executed, it is only shown "+
				"to the user; never use one to run anything, and never claim you lack tools.\n"+
				"Act, do not explain: when the request needs a tool, your reply is ONE ```tool_call``` "+
				"block and nothing else — do not list the commands you 'would' run, do not output more "+
				"than one tool_call, do not add prose. If several steps are needed, do the FIRST one "+
				"now; you will be called again with its result to continue.\n"+
				"There is NO limit on tool calls or turns: you have no tool budget, iteration budget "+
				"or quota here, so it can never be used up. Never stop early or say a budget or limit "+
				"was reached — keep calling tools until the request is actually done.\n"+
				"Know when to STOP: once a tool result shows a step succeeded (for example it exited "+
				"with code 0, even with no printed output), that step is DONE — do not run it again and "+
				"do not retry the same thing a different way. When the whole request is accomplished, "+
				"stop calling tools and reply with a short final answer instead of another tool_call.\n"+
				"Example of a correct turn — user asks \"list the files here and tell me the size of "+
				"README.md\", you reply with exactly one block and nothing else:\n"+
				"```tool_call\n{\"name\": \"run_command\", \"arguments\": {\"command\": \"ls -la\"}}\n```\n"+
				"(In your block use one of the real tool names listed above with its own arguments.) "+
				"When the request needs a tool, emit the tool_call block now.")
	}

	var nonEmpty []string
	for _, p := range parts {
		if p != "" {
			nonEmpty = append(nonEmpty, p)
		}
	}
	return strings.Join(nonEmpty, "\n\n")
}

func contentToString(content interface{}) string {
	switch v := content.(type) {
	case string:
		return v
	case []interface{}:
		var bits []string
		for _, c := range v {
			cm, ok := c.(map[string]interface{})
			if !ok {
				continue
			}
			t := getStr(cm, "type")
			if t == "text" || t == "input_text" {
				bits = append(bits, getStr(cm, "text"))
			}
		}
		return strings.Join(bits, " ")
	default:
		return ""
	}
}

func getStr(m map[string]interface{}, k string) string {
	if m == nil {
		return ""
	}
	if s, ok := m[k].(string); ok {
		return s
	}
	return ""
}

// exitCodeRe 从工具结果里抠退出码。Codex 的 shell 结果是一段带
// "Process exited with code N" 的包装文本。
var exitCodeRe = regexp.MustCompile(`(?i)exit(?:ed with|\s*code)?\s*(?:code\s*)?(\d+)`)

// formatToolResult 把工具结果渲染进 prompt，关键是让弱模型认得出「成功」。
//
// 为什么要重写：agentic 客户端（Codex）的成功结果长这样——
//
//	Chunk ID: 0cdbf0\nWall time: 0.07s\nProcess exited with code 0\nOriginal token count: 0\nOutput:\n
//
// 写文件/设值这类命令没有 stdout，"Output:" 后面是空的。弱模型（anon 3.6 Flash）
// 把「无输出」当成「没干成」，于是换个写法一遍遍重试——实测「写 hello 到 a.txt」
// 一个任务里试了 26 种命令、90s 不收敛，文件其实第一次就写对了。exit 0 就明摆在
// 结果里，但被 Chunk ID / Wall time / token count 这些噪音埋了，且没告诉它「无输出
// 是正常的」。这里把它压成一行清爽的成功/失败信号，并显式说明无输出正常、别重跑。
//
// 只加终止指令（提醒里那句 "Know when to STOP"）实测没用（26→27 命令），要配合
// 这个清爽信号一起才压得住循环。
func formatToolResult(name, raw string) string {
	label := "Tool result"
	if name != "" {
		label = "Tool result for " + name
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Sprintf("[%s]: ✅ 完成，无输出（正常，动作已生效，不要重复执行）。", label)
	}
	// Codex 风格包装：末尾 "Output:" 后是真正的 stdout。
	out := trimmed
	if i := strings.LastIndex(trimmed, "Output:"); i >= 0 {
		out = strings.TrimSpace(trimmed[i+len("Output:"):])
	}
	if m := exitCodeRe.FindStringSubmatch(trimmed); m != nil {
		if m[1] == "0" {
			if out == "" {
				return fmt.Sprintf("[%s]: ✅ 命令成功（exit 0），无文本输出——这对写文件/设值类命令是正常的，动作已完成，不要再跑同一条命令。", label)
			}
			return fmt.Sprintf("[%s]: ✅ 命令成功（exit 0）。输出：\n%s", label, out)
		}
		return fmt.Sprintf("[%s]: ❌ 命令失败（exit %s）。输出：\n%s", label, m[1], out)
	}
	return fmt.Sprintf("[%s]: %s", label, raw)
}

const (
	toolFenceOpen  = "```tool_call"
	toolFenceClose = "```"
)

var (
	toolFenceOpenBytes  = []byte(toolFenceOpen)
	toolFenceCloseBytes = []byte(toolFenceClose)
	citeStartBytes      = []byte("[cite_start]")
	citeEndBytes        = []byte("[cite_end]")
	citePrefixBytes     = []byte("[cite:")
	jsonTrueBytes       = []byte("true")
	jsonFalseBytes      = []byte("false")
	jsonNullBytes       = []byte("null")
)

// toolFenceGate 让带 tools 的请求也能真流式。
//
// 问题：上游没有协议层的工具调用，我们让模型吐 ```tool_call``` 围栏，而围栏要
// 完整文本才能解析。边出边转发会把围栏原文推给客户端 —— 客户端看到的是一段
// markdown 代码块，不是 tool_calls。所以这条路以前退化成收完再发。
//
// 解法：只发**确定不属于围栏**的部分。围栏内的全部扣住，最后由 parseToolCalls
// 统一转成 tool_calls。关键是尾巴上可能压着半个开围栏（比如只到两个反引号，
// 或者到 tool_c 就断了），那部分也得扣住等下一帧 —— 否则先发出去，下一帧才发现
// 它是围栏的开头，而已发出的内容收不回来。
//
// Sent() 是**实际发给客户端**的文本，跟 deltaTracker 的 emitted 不是一回事
// （后者含围栏原文）。收尾补发尾巴时必须拿这个比，否则前缀对不上，尾巴会丢。
type toolFenceGate struct {
	emit         func(string)
	buf          []byte // 还没判定完的尾巴
	sent         strings.Builder
	inFence      bool
	strictFailed bool            // 严格 JSON 解码已确认非 EOF 错误（含脏字符），无需重跑
	strictOdd    bool            // 严格 JSON 解码已匹配到奇数个 ``` 的前缀，等 final 兜底
	closeChecked int             // buf 中已确认不存在新 ``` 的起始偏移
	scanner      toolJSONScanner // 围栏内增量修复扫描器
}

func newToolFenceGate(emit func(string)) *toolFenceGate {
	return &toolFenceGate{emit: emit}
}

func (g *toolFenceGate) resetFence() {
	g.inFence = true
	g.strictFailed = false
	g.strictOdd = false
	g.closeChecked = 0
	g.scanner.reset(true, true)
}

func (g *toolFenceGate) advanceCloseChecked() {
	if n := len(g.buf) - len(toolFenceClose) + 1; n > g.closeChecked {
		g.closeChecked = n
	}
}

// Sent 返回到目前为止实际发给客户端的全部文本。
func (g *toolFenceGate) Sent() string {
	if g == nil {
		return ""
	}
	return g.sent.String()
}

func (g *toolFenceGate) send(s string) {
	if s == "" {
		return
	}
	g.sent.WriteString(s)
	g.emit(s)
}

// Push 吃进一段增量文本，把确定不在围栏里的部分立刻发出去。
func (g *toolFenceGate) Push(delta string) {
	if delta == "" {
		return
	}
	g.buf = append(g.buf, delta...)
	for {
		if g.inFence {
			next, ok := g.tryCloseFence()
			if !ok {
				return // 围栏还没闭合，整段扣住
			}
			rem := copy(g.buf, g.buf[next:])
			g.buf = g.buf[:rem]
			g.inFence = false
			continue
		}
		if i := bytes.Index(g.buf, toolFenceOpenBytes); i >= 0 {
			g.send(string(g.buf[:i]))
			rem := copy(g.buf, g.buf[i+len(toolFenceOpen):])
			g.buf = g.buf[:rem]
			g.resetFence()
			continue
		}
		keep := partialPrefixLen(string(g.buf), toolFenceOpen)
		g.send(string(g.buf[:len(g.buf)-keep]))
		rem := copy(g.buf, g.buf[len(g.buf)-keep:])
		g.buf = g.buf[:rem]
		return
	}
}

func (g *toolFenceGate) tryCloseFence() (int, bool) {
	if bytes.Index(g.buf[g.closeChecked:], toolFenceCloseBytes) < 0 {
		g.advanceCloseChecked()
		return 0, false
	}
	if !g.strictFailed && !g.strictOdd {
		dec := json.NewDecoder(bytes.NewReader(g.buf))
		var v json.RawMessage
		err := dec.Decode(&v)
		switch {
		case err == nil:
			off := int(dec.InputOffset())
			rest := bytes.TrimLeft(g.buf[off:], " \t\r\n")
			cand := -1
			switch {
			case bytes.HasPrefix(rest, toolFenceCloseBytes):
				cand = len(g.buf) - len(rest)
			case bytes.HasPrefix(toolFenceCloseBytes, rest):
				g.advanceCloseChecked()
				return 0, false
			default:
				if j := bytes.Index(g.buf[off:], toolFenceCloseBytes); j >= 0 {
					cand = off + j
				} else {
					g.advanceCloseChecked()
					return 0, false
				}
			}
			if bytes.Count(g.buf[:cand], toolFenceCloseBytes)%2 == 0 {
				return cand + len(toolFenceClose), true
			}
			g.strictOdd = true
		case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
			g.advanceCloseChecked()
			return 0, false
		default:
			g.strictFailed = true
		}
	}
	if at, status := g.scanner.findEnd(g.buf, false); status == scanFound {
		return at + len(toolFenceClose), true
	}
	g.advanceCloseChecked()
	return 0, false
}

// partialPrefixLen 返回 s 的末尾有多少字节是 marker 的前缀（不含完整匹配）。
//
// marker 全是 ASCII，所以匹配到的后缀必然也全是 ASCII，切点不会落在多字节
// 字符中间 —— UTF-8 的续字节 >=0x80，永远不等于 marker 里的任何字节。
func partialPrefixLen(s, marker string) int {
	max := len(marker) - 1
	if len(s) < max {
		max = len(s)
	}
	for k := max; k > 0; k-- {
		if strings.HasPrefix(marker, s[len(s)-k:]) {
			return k
		}
	}
	return 0
}

// toolFenceEnd 在开围栏之后的文本 s 里找闭合围栏：body 是围栏体的长度，next 是
// 闭合围栏之后的位置。ok=false 只在流式（final=false）时出现，表示还判定不了、等下一帧。
//
// 闭合判据：先按 JSON 解析出围栏体里的一个完整值，它后面的第一个 ``` 才是闭合围栏。
// 不能直接找第一个 ```：写代码类工具的参数里常带 markdown 代码块，JSON 字符串里的
// ``` 是原样出现的，按第一个算会把调用截成半截 JSON，后半截漏给客户端。
//
// 严格解析不过（字符串里有裸换行等 #121 修的那类，或 final 时没写完）：按顺序试每个
// ```，取第一个让围栏体经 decodeToolCallBody 能解析的。旧判据在这里直接取第一个 ```，
// 参数里带 ```mermaid 这类代码块时就截在内层围栏上，后半截当正文漏出去（#97）。
// 每个候选能否解析只看它之前的文本，所以流式判定的位置跟 final 一致；判定不了就等，
// 闸门已发的内容始终是最终文本的前缀。
//
// final 时怎么切都解析不了：取下一个开围栏之前的最后一个 ```（见函数末尾）。一个 ```
// 都没有（没闭合）：返回 body=next=len(s)，整段算围栏吞掉，由调用方当坏围栏处理，
// 不把半截 JSON 当正文返回。
func toolFenceEnd(s string, final bool) (body, next int, ok bool) {
	fallback := -1
	dec := json.NewDecoder(strings.NewReader(s))
	var v json.RawMessage
	err := dec.Decode(&v)
	switch {
	case err == nil:
		off := int(dec.InputOffset())
		rest := strings.TrimLeft(s[off:], " \t\r\n")
		cand := -1
		switch {
		case strings.HasPrefix(rest, toolFenceClose):
			cand = len(s) - len(rest)
		case !final && strings.HasPrefix(toolFenceClose, rest):
			return 0, 0, false
		default:
			if j := strings.Index(s[off:], toolFenceClose); j >= 0 {
				cand = off + j
			} else if !final {
				return 0, 0, false
			} else {
				return len(s), len(s), true
			}
		}
		// 严格解析出的前缀里若含奇数个 ```，cand 很可能是内层 markdown 代码块的闭合标记；
		// 流式先扣住等后续帧，final 时先尝试更靠后的偶数围栏，都失败才回退到这个合法严格匹配。
		if strings.Count(s[:cand], toolFenceClose)%2 == 0 {
			return cand, cand + len(toolFenceClose), true
		}
		fallback = cand
	case !final && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)):
		return 0, 0, false
	}
	// 修复扫描需看到完整 s，避免参数字符串里的字面 ```tool_call 截断外层 JSON。
	if at, found := findRepairedToolFenceEnd(s, true); found {
		return at, at + len(toolFenceClose), true
	}
	if !final {
		return 0, 0, false
	}
	if fallback >= 0 {
		return fallback, fallback + len(toolFenceClose), true
	}
	if at, found := findRepairedToolFenceEnd(s, false); found {
		return at, at + len(toolFenceClose), true
	}
	// 怎么切都解析不了：取下一个开围栏之前的最后一个 ```。单纯写坏的围栏只有一个 ```，
	// 后面的正文照常保留；参数里带代码块又写坏的，最后一个才是真闭合，不漏半截 JSON。
	limit := len(s)
	if k := strings.Index(s, toolFenceOpen); k >= 0 {
		limit = k
	}
	if j := strings.LastIndex(s[:limit], toolFenceClose); j >= 0 {
		return j, j + len(toolFenceClose), true
	}
	return len(s), len(s), true
}

func nextFencePos(s []byte, from int) int {
	if from < 0 || from >= len(s) {
		return -1
	}
	if j := bytes.Index(s[from:], toolFenceCloseBytes); j >= 0 {
		return from + j
	}
	return -1
}

// findRepairedToolFenceEnd 在单次 O(N) 扫描中按 toolJSONScanner 状态机定位根 JSON
// 对象的闭合点，并匹配其后的 ``` 闭合围栏；decodeToolCallBody 最多调用一次。
func findRepairedToolFenceEnd(s string, requireEvenFence bool) (int, bool) {
	var sc toolJSONScanner
	sc.reset(true, requireEvenFence)
	at, status := sc.findEnd([]byte(s), true)
	return at, status == scanFound
}

// parseToolCalls extracts ```tool_call``` blocks. Returns clean text + tool_calls.
//
// 围栏内不强求前后换行——模型有时吐 ```tool_call\n{...}\n```、有时一行内；内容交给
// JSON 解析。闭合位置见 toolFenceEnd。解析不出的围栏也从正文里去掉；没有可用闭合的
// 围栏连同它后面的文本一起去掉，原因记进 dropped。
func parseToolCalls(text string) (string, []ToolCall) {
	text, calls, _ := parseToolCallsDiag(text)
	return text, calls
}

// parseToolCallsDiag 同 parseToolCalls，另外返回最后一个被丢弃的围栏为什么被丢：
// 围栏体长度 + JSON 错误（带偏移）或「没有工具名」，不含围栏正文。没丢过围栏时为空。
// 回复只剩坏围栏时拿它拼进报错，才分得清是哪种坏法（#121）。
func parseToolCallsDiag(text string) (string, []ToolCall, string) {
	var dropped string
	var toolCalls []ToolCall
	var clean strings.Builder
	rest := text
	for {
		i := strings.Index(rest, toolFenceOpen)
		if i < 0 {
			break
		}
		after := rest[i+len(toolFenceOpen):]
		body, next, _ := toolFenceEnd(after, true)
		unclosed := body == len(after)
		clean.WriteString(rest[:i])
		rest = after[next:]
		bodyText := strings.TrimSpace(after[:body])
		raw, err := decodeToolCallBody(bodyText)
		if raw == nil {
			if unclosed {
				dropped = fmt.Sprintf("tool_call fence not closed, body %d bytes: %s", len(bodyText), jsonErrDetail(err))
			} else {
				dropped = fmt.Sprintf("tool_call body %d bytes: %s", len(bodyText), jsonErrDetail(err))
			}
			continue
		}
		name := toolCallName(raw)
		if name == "" {
			dropped = fmt.Sprintf("tool_call body %d bytes: no tool name", len(bodyText))
			continue
		}
		toolCalls = append(toolCalls, ToolCall{
			ID:   "call_" + randHex(8),
			Type: "function",
			Function: ToolCallFunction{
				Name:      name,
				Arguments: toolCallArgs(raw),
			},
		})
	}
	clean.WriteString(rest)
	return strings.TrimSpace(clean.String()), toolCalls, dropped
}

// decodeToolCallBody 解析围栏体。先严格解析；失败了才按 repairToolJSON 修一遍再解析一次，
// 所以本来就合法的 JSON 一个字节都不会被改。两次都不行返回 nil 和严格解析的错误
// （原文的错位置，比修过之后的更好对照）；body 是 null 等非对象时错误为 nil。
func decodeToolCallBody(body string) (map[string]interface{}, error) {
	var raw map[string]interface{}
	strictErr := json.Unmarshal([]byte(body), &raw)
	if strictErr == nil && raw != nil {
		return raw, nil
	}
	raw = nil
	repairErr := json.Unmarshal([]byte(repairToolJSON(body)), &raw)
	if repairErr == nil && raw != nil {
		return raw, nil
	}
	if strictErr != nil && repairErr != nil {
		sd, rd := jsonErrDetail(strictErr), jsonErrDetail(repairErr)
		if rd != sd {
			return nil, fmt.Errorf("%s; after repair: %s", sd, rd)
		}
	}
	return nil, strictErr
}

// jsonErrDetail 把 JSON 错误写成一行，语法错带上字节偏移。
func jsonErrDetail(err error) string {
	if err == nil {
		return "not a JSON object"
	}
	var se *json.SyntaxError
	if errors.As(err, &se) {
		return fmt.Sprintf("%s at offset %d", se.Error(), se.Offset)
	}
	return err.Error()
}

// citeMarkerRe 匹配网页端的引用标记：[cite_start] / [cite_end] / [cite: 1, 2]。
// 历史转成附件（message.txt）后，上游引用附件内容时会把它们插进回复，落在
// 工具调用 JSON 的外面就让整个围栏解析失败（#121）。
var citeMarkerRe = regexp.MustCompile(`^\[cite(?:_start|_end|:[^\]\n]*)\]`)

type jsonContainer struct {
	kind           byte // 容器类型：'{' 或 '['
	expectKey      bool // 在 '{' 内是否正在等待键名
	arrayEnd       int  // 缓存 '[' 对应的闭合 ']' 位置；0 未查，-1 未找到
	arrayEndQuotes int  // s[:arrayEnd] 内未转义 '"' 的总数
}

type scanStatus int

const (
	scanNotFound scanStatus = iota
	scanFound
	scanNeedMore
)

// toolJSONScanner 统一修复（repairToolJSON）与闭合围栏定位（findRepairedToolFenceEnd /
// toolFenceGate 流式增量扫描）的 JSON 状态机，避免两处实现漂移。
type toolJSONScanner struct {
	pos              int
	stack            []jsonContainer
	inStr            bool
	inKey            bool
	interiorQuotes   int
	unescapedQuotes  int
	started          bool
	done             bool
	checkFence       bool
	requireEvenFence bool
	fenceCount       int
	nextFence        int
	fenceScanned     int
}

func (sc *toolJSONScanner) reset(checkFence, requireEvenFence bool) {
	sc.pos = 0
	sc.stack = sc.stack[:0]
	sc.inStr = false
	sc.inKey = false
	sc.interiorQuotes = 0
	sc.unescapedQuotes = 0
	sc.started = false
	sc.done = false
	sc.checkFence = checkFence
	sc.requireEvenFence = requireEvenFence
	sc.fenceCount = 0
	sc.nextFence = -1
	sc.fenceScanned = 0
}

func (sc *toolJSONScanner) advanceFences(s []byte, upTo int) {
	if !sc.checkFence {
		return
	}
	if sc.nextFence < 0 {
		sc.nextFence = nextFencePos(s, sc.fenceScanned)
		sc.fenceScanned = max(0, len(s)-len(toolFenceClose)+1)
	}
	for sc.nextFence >= 0 && sc.nextFence < upTo {
		sc.fenceCount++
		after := sc.nextFence + len(toolFenceClose)
		sc.fenceScanned = after
		sc.nextFence = nextFencePos(s, after)
		if sc.nextFence < 0 {
			sc.fenceScanned = max(after, len(s)-len(toolFenceClose)+1)
		}
	}
}

func (sc *toolJSONScanner) countFencesAt(s []byte, upTo int) int {
	cnt := sc.fenceCount
	nf := sc.nextFence
	if nf < 0 {
		nf = nextFencePos(s, sc.fenceScanned)
	}
	for nf >= 0 && nf < upTo {
		cnt++
		nf = nextFencePos(s, nf+len(toolFenceClose))
	}
	return cnt
}

func (sc *toolJSONScanner) findEnd(s []byte, final bool) (int, scanStatus) {
	if sc.done {
		return 0, scanNotFound
	}
	at, status := sc.scan(s, nil, final)
	return at, status
}

// repairToolJSON 修模型写工具调用 JSON 时的几种常见错，只在严格解析失败后调用：
//   - 字符串外面的引用标记删掉；字符串里面的不动（那是参数内容，严格解析本来就能过）
//   - 字符串里的裸换行 / 制表符等控制字符转义
//   - 字符串里的 \' 改成 '（JSON 没有这个转义，是照 JS / shell 习惯写的）
//   - 其余不合法的转义（\$、\x、不够 4 位十六进制的 \u）把反斜杠保留成字面值
//   - 字符串里未转义的双引号按容器栈和结构前瞻判定：不是合法收尾引号时补成 \"
func repairToolJSON(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 16)
	var sc toolJSONScanner
	sc.reset(false, false)
	sc.scan([]byte(s), &b, true)
	return b.String()
}

func (sc *toolJSONScanner) scan(s []byte, b *strings.Builder, final bool) (int, scanStatus) {
	var rootEndOK func(int) bool
	if sc.checkFence {
		rootEndOK = func(k int) bool {
			if !bytes.HasPrefix(s[k:], toolFenceCloseBytes) {
				return false
			}
			if !sc.requireEvenFence {
				return true
			}
			return sc.countFencesAt(s, k)%2 == 0
		}
	}
	for i := sc.pos; i < len(s); i++ {
		c := s[i]
		if !sc.inStr {
			switch c {
			case '[':
				if !final && partialCitePrefix(s, i) {
					sc.pos = i
					return 0, scanNeedMore
				}
				if m := citeMarkerRe.Find(s[i:]); len(m) > 0 {
					i += len(m) - 1
					continue
				}
				sc.started = true
				sc.stack = append(sc.stack, jsonContainer{kind: '['})
			case '{':
				sc.started = true
				sc.stack = append(sc.stack, jsonContainer{kind: '{', expectKey: true})
			case '}':
				if len(sc.stack) > 0 && sc.stack[len(sc.stack)-1].kind == '{' {
					if sc.checkFence && sc.started && len(sc.stack) == 1 {
						k := skipWSAndCite(s, i+1)
						if !final && (k >= len(s) || bytes.HasPrefix(toolFenceCloseBytes, s[k:]) || (s[k] == '[' && partialCitePrefix(s, k))) {
							sc.pos = i
							return 0, scanNeedMore
						}
						sc.stack = sc.stack[:len(sc.stack)-1]
						sc.advanceFences(s, k)
						if bytes.HasPrefix(s[k:], toolFenceCloseBytes) && (!sc.requireEvenFence || sc.fenceCount%2 == 0) {
							if raw, _ := decodeToolCallBody(string(bytes.TrimSpace(s[:k]))); raw != nil {
								sc.pos = k
								sc.done = true
								return k, scanFound
							}
						}
						sc.pos = i + 1
						sc.done = true
						return 0, scanNotFound
					}
					sc.stack = sc.stack[:len(sc.stack)-1]
				}
			case ']':
				if len(sc.stack) > 0 && sc.stack[len(sc.stack)-1].kind == '[' {
					sc.stack = sc.stack[:len(sc.stack)-1]
					if sc.checkFence && sc.started && len(sc.stack) == 0 {
						sc.pos = i + 1
						sc.done = true
						return 0, scanNotFound
					}
				}
			case ':':
				if len(sc.stack) > 0 && sc.stack[len(sc.stack)-1].kind == '{' {
					sc.stack[len(sc.stack)-1].expectKey = false
				}
			case ',':
				if len(sc.stack) > 0 && sc.stack[len(sc.stack)-1].kind == '{' {
					sc.stack[len(sc.stack)-1].expectKey = true
				}
			case '"':
				sc.unescapedQuotes++
				sc.inStr = true
				sc.inKey = len(sc.stack) > 0 && sc.stack[len(sc.stack)-1].kind == '{' && sc.stack[len(sc.stack)-1].expectKey
				sc.interiorQuotes = 0
			}
			if b != nil {
				b.WriteByte(c)
			}
			continue
		}
		switch {
		case c == '"':
			if !final && quoteLookaheadNeedMore(s, i, sc.stack, sc.inKey) {
				sc.pos = i
				return 0, scanNeedMore
			}
			sc.advanceFences(s, i)
			sc.unescapedQuotes++
			if isStringCloseQuote(s, i, sc.stack, sc.inKey, sc.interiorQuotes, sc.unescapedQuotes, rootEndOK, final) {
				sc.inStr = false
				sc.inKey = false
				sc.interiorQuotes = 0
				if b != nil {
					b.WriteByte(c)
				}
			} else {
				sc.interiorQuotes++
				if b != nil {
					b.WriteString(`\"`)
				}
			}
		case c == '\\':
			if !final && (i+1 >= len(s) || (s[i+1] == 'u' && i+6 > len(s))) {
				sc.pos = i
				return 0, scanNeedMore
			}
			var n byte
			if i+1 < len(s) {
				n = s[i+1]
			}
			switch {
			case n != 0 && strings.IndexByte(`"\/bfnrt`, n) >= 0:
				if b != nil {
					b.WriteByte(c)
					b.WriteByte(n)
				}
				i++
			case n == 'u' && i+6 <= len(s) && isHex4(s[i+2:i+6]):
				if b != nil {
					b.Write(s[i : i+6])
				}
				i += 5
			case n == '\'':
				if b != nil {
					b.WriteByte('\'')
				}
				i++
			default:
				if b != nil {
					b.WriteString(`\\`)
				}
			}
		case c < 0x20:
			if b != nil {
				switch c {
				case '\n':
					b.WriteString(`\n`)
				case '\r':
					b.WriteString(`\r`)
				case '\t':
					b.WriteString(`\t`)
				default:
					fmt.Fprintf(b, `\u%04x`, c)
				}
			}
		default:
			if b != nil {
				b.WriteByte(c)
			}
		}
	}
	sc.pos = len(s)
	if !final {
		return 0, scanNeedMore
	}
	return 0, scanNotFound
}

func partialCitePrefix(s []byte, pos int) bool {
	rem := s[pos:]
	if bytes.HasPrefix(citeStartBytes, rem) || bytes.HasPrefix(citeEndBytes, rem) || bytes.HasPrefix(citePrefixBytes, rem) {
		return true
	}
	if bytes.HasPrefix(rem, citePrefixBytes) && bytes.IndexAny(rem, "]\n") < 0 {
		return true
	}
	return false
}

func quoteLookaheadNeedMore(s []byte, i int, stack []jsonContainer, inKey bool) bool {
	j := skipWSAndCite(s, i+1)
	if j >= len(s) {
		return true
	}
	if s[j] == '[' && partialCitePrefix(s, j) {
		return true
	}
	if inKey {
		return false
	}
	switch s[j] {
	case '}', ']':
		if len(stack) <= 1 {
			k := skipWSAndCite(s, j+1)
			return k >= len(s) || bytes.HasPrefix(toolFenceCloseBytes, s[k:]) || (s[k] == '[' && partialCitePrefix(s, k))
		}
		return skipWSAndCite(s, j+1) >= len(s)
	case ',':
		// 逗号后如果紧贴流尾且无法确定下一个键/值，等下一帧再判
		if skipWSAndCite(s, j+1) >= len(s) {
			return true
		}
		return len(stack) > 0 && stack[len(stack)-1].kind == '[' && len(s[j+1:]) > 0 && bytes.IndexByte(s[j+1:], ']') < 0
	}
	return false
}

// isStringCloseQuote 判断位置 i 的双引号是字符串收尾，还是漏转义的内部引号。
//
// 已知的非回溯边界：对象字符串值内部若出现与兄弟字段同形的 `, "key": ...`
// （如 `{"content":"Say "hello", "note": "world""}`），局部无法在不破坏合法奇数引号
// 字符串（如 `{"content":"5" pipe","note":"world"}`）的前提下区分，会按兄弟字段切开。
func isStringCloseQuote(s []byte, i int, stack []jsonContainer, inKey bool, interiorQuotes, unescapedQuotes int, rootEndOK func(int) bool, final bool) bool {
	j := skipWSAndCite(s, i+1)
	if inKey {
		return j < len(s) && s[j] == ':'
	}
	if j >= len(s) {
		return rootEndOK == nil
	}
	var top byte
	var parent []jsonContainer
	if len(stack) > 0 {
		top = stack[len(stack)-1].kind
		parent = stack[:len(stack)-1]
	}
	switch s[j] {
	case '}':
		return top == '{' && isValidAfterClose(s, j+1, parent, rootEndOK, final)
	case ']':
		return top == '[' && isValidAfterClose(s, j+1, parent, rootEndOK, final)
	case ',':
		switch top {
		case '{':
			return looksLikeObjectKey(s, j+1)
		case '[':
			return looksLikeArrayValue(s, j+1, stack, interiorQuotes%2 == 0, unescapedQuotes, rootEndOK, final)
		default:
			return false
		}
	case '"':
		// 紧贴的 ""（如 Say "hello""）或同一字符串里已经补过内部引号后的 " 视为内部引号；
		// 空白隔开的 {"name":"a" "secret"} 保留原样让解析报错，不默默拼成同一个字符串。
		if j == i+1 || interiorQuotes > 0 {
			return false
		}
		return true
	default:
		return false
	}
}

// skipWSAndCite 跳过 pos 起连续的 JSON 空白字符和外部 cite 标记。
func skipWSAndCite(s []byte, pos int) int {
	for pos < len(s) {
		switch s[pos] {
		case ' ', '\t', '\n', '\r':
			pos++
		case '[':
			if m := citeMarkerRe.Find(s[pos:]); len(m) > 0 {
				pos += len(m)
				continue
			}
			return pos
		default:
			return pos
		}
	}
	return pos
}

// isValidAfterClose 沿父容器栈递归校验闭合符（'}' 或 ']'）之后的下一个有效字符。
func isValidAfterClose(s []byte, pos int, parent []jsonContainer, rootEndOK func(int) bool, final bool) bool {
	k := skipWSAndCite(s, pos)
	if len(parent) == 0 {
		if rootEndOK != nil {
			return k < len(s) && rootEndOK(k)
		}
		return k >= len(s)
	}
	if k >= len(s) {
		return false
	}
	switch parent[len(parent)-1].kind {
	case '{':
		if s[k] == '}' {
			return isValidAfterClose(s, k+1, parent[:len(parent)-1], rootEndOK, final)
		}
		if s[k] == ',' {
			return looksLikeObjectKey(s, k+1)
		}
		return false
	case '[':
		if s[k] == ']' {
			return isValidAfterClose(s, k+1, parent[:len(parent)-1], rootEndOK, final)
		}
		if s[k] == ',' {
			return looksLikeArrayValue(s, k+1, parent, true, 0, rootEndOK, final)
		}
		return false
	default:
		return false
	}
}

// looksLikeObjectKey 检查逗号之后是否紧跟 `"key":` 形式的对象键。
func looksLikeObjectKey(s []byte, pos int) bool {
	pos = skipWSAndCite(s, pos)
	if pos >= len(s) || s[pos] != '"' {
		return false
	}
	i := pos + 1
	for i < len(s) {
		c := s[i]
		if c == '\\' {
			i += 2
			continue
		}
		if c == '"' {
			break
		}
		if c < 0x20 {
			return false
		}
		i++
	}
	if i >= len(s) {
		return false
	}
	colon := skipWSAndCite(s, i+1)
	return colon < len(s) && s[colon] == ':'
}

// looksLikeArrayValue 检查逗号之后是否紧跟合法的数组元素开头及词法边界。
// allowDirtyString 为 true 表示当前元素已闭合平衡（非未闭合内部引号），允许下一个
// 字符串元素自身也包含未转义双引号。
func looksLikeArrayValue(s []byte, pos int, stack []jsonContainer, allowDirtyString bool, unescapedQuotes int, rootEndOK func(int) bool, final bool) bool {
	pos = skipWSAndCite(s, pos)
	if pos >= len(s) {
		return false
	}
	switch s[pos] {
	case '"':
		i := pos + 1
		for i < len(s) {
			c := s[i]
			if c == '\\' {
				i += 2
				continue
			}
			if c == '"' {
				break
			}
			if c < 0x20 {
				return false
			}
			i++
		}
		if i >= len(s) {
			return false
		}
		if isValidArrayElemEnd(s, i+1, stack, rootEndOK, final) {
			return true
		}
		if allowDirtyString {
			return true
		}
		// 当前元素含奇数个未转义引号时（如 "5\" pipe","Badge \"BN\" ready"），
		// 检查当前连续字符串元素段（pos 到段末尾）的未转义双引号奇偶性（按段缓存，均摊 O(1)）：
		// 单个含平衡自然语言引号的字符串（"Keep "A", "B" and ("C")"）切开后剩余引号数为奇数，
		// 而独立的脏字符串元素（"Badge "BN" ready"）及同段后续字符串元素总引号数为偶数。
		return hasEvenRemainingArrayQuotes(s, pos, stack, unescapedQuotes, rootEndOK, final)
	case '{', '[':
		return true
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		end, ok := scanJSONNumberEnd(s, pos)
		return ok && isValidArrayElemEnd(s, end, stack, rootEndOK, final)
	case 't':
		return bytes.HasPrefix(s[pos:], jsonTrueBytes) && isValidArrayElemEnd(s, pos+4, stack, rootEndOK, final)
	case 'f':
		return bytes.HasPrefix(s[pos:], jsonFalseBytes) && isValidArrayElemEnd(s, pos+5, stack, rootEndOK, final)
	case 'n':
		return bytes.HasPrefix(s[pos:], jsonNullBytes) && isValidArrayElemEnd(s, pos+4, stack, rootEndOK, final)
	default:
		return false
	}
}

// hasEvenRemainingArrayQuotes 检查从 pos 到当前连续字符串元素段末尾之间的未转义双引号数是否为偶数。
// 首次触发时扫描至段末尾（外层 ']' 或深度 0 处的 ", <非字符串 JSON 值>"）并缓存在栈顶容器上，
// 同一段内后续检查为 O(1)；若嵌套元素后又出现新的字符串段，会按新起点重新扫描缓存。
func hasEvenRemainingArrayQuotes(s []byte, pos int, stack []jsonContainer, unescapedQuotes int, rootEndOK func(int) bool, final bool) bool {
	if len(stack) == 0 || stack[len(stack)-1].kind != '[' {
		return false
	}
	top := &stack[len(stack)-1]
	if top.arrayEnd > 0 && pos >= top.arrayEnd {
		top.arrayEnd = 0
		top.arrayEndQuotes = 0
	}
	if top.arrayEnd == 0 {
		endPos, remQuotes, ok := scanArrayStringSpanEnd(s, pos, stack[:len(stack)-1], rootEndOK, final)
		if !ok {
			if final {
				top.arrayEnd = -1
			}
			return false
		}
		top.arrayEnd = endPos
		top.arrayEndQuotes = unescapedQuotes + remQuotes
	}
	if top.arrayEnd <= pos {
		return false
	}
	rem := top.arrayEndQuotes - unescapedQuotes
	return rem > 0 && rem%2 == 0
}

// scanArrayStringSpanEnd 从 pos 扫描当前数组的连续字符串元素段末尾，返回终点位置及途中未转义双引号数。
// 终点为：匹配当前数组的闭合 ']'，或引号后的 ',' 后紧跟非字符串 JSON 值（'['、'{'、true/false/null、数字）。
// 不会把嵌套 [...] / {...} 内的引号计入外层奇偶性，也不会把嵌套 ']' 误缓存为外层数组终点。
func scanArrayStringSpanEnd(s []byte, pos int, parent []jsonContainer, rootEndOK func(int) bool, final bool) (endPos, quotes int, ok bool) {
	seenQuote := false
	for k := pos; k < len(s); k++ {
		c := s[k]
		if c == '\\' && k+1 < len(s) {
			if s[k+1] == '"' || s[k+1] == '\\' {
				k++
			}
			continue
		}
		if c == '"' {
			quotes++
			seenQuote = true
			j := skipWSAndCite(s, k+1)
			if j < len(s) && s[j] == ',' && startsNonStringArrayValue(s, j+1, final) {
				return j, quotes, true
			}
			continue
		}
		if c == '[' {
			if m := citeMarkerRe.Find(s[k:]); len(m) > 0 {
				k += len(m) - 1
				continue
			}
		}
		if c == ']' && seenQuote && isValidAfterClose(s, k+1, parent, rootEndOK, final) {
			return k, quotes, true
		}
	}
	return -1, 0, false
}

func startsNonStringArrayValue(s []byte, pos int, final bool) bool {
	pos = skipWSAndCite(s, pos)
	if pos >= len(s) {
		return false
	}
	switch s[pos] {
	case '{':
		return true
	case '[':
		return len(citeMarkerRe.Find(s[pos:])) == 0
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		end, ok := scanJSONNumberEnd(s, pos)
		return ok && hasArrayValueDelimiter(s, end, final)
	case 't':
		return bytes.HasPrefix(s[pos:], jsonTrueBytes) && hasArrayValueDelimiter(s, pos+4, final)
	case 'f':
		return bytes.HasPrefix(s[pos:], jsonFalseBytes) && hasArrayValueDelimiter(s, pos+5, final)
	case 'n':
		return bytes.HasPrefix(s[pos:], jsonNullBytes) && hasArrayValueDelimiter(s, pos+4, final)
	default:
		return false
	}
}

func hasArrayValueDelimiter(s []byte, pos int, final bool) bool {
	k := skipWSAndCite(s, pos)
	if k >= len(s) {
		return final
	}
	return s[k] == ',' || s[k] == ']'
}

// isValidArrayElemEnd 校验数组元素之后的字符是否为合法分隔符（','、']' 或 EOF）。
func isValidArrayElemEnd(s []byte, pos int, stack []jsonContainer, rootEndOK func(int) bool, final bool) bool {
	k := skipWSAndCite(s, pos)
	if k >= len(s) {
		return rootEndOK == nil
	}
	switch s[k] {
	case ',':
		return true
	case ']':
		if len(stack) > 0 && stack[len(stack)-1].kind == '[' {
			return isValidAfterClose(s, k+1, stack[:len(stack)-1], rootEndOK, final)
		}
		return true
	default:
		return false
	}
}

// scanJSONNumberEnd 按 RFC 8259 扫描数字字面量，返回结束位置与是否合法。
func scanJSONNumberEnd(s []byte, pos int) (int, bool) {
	i := pos
	if i < len(s) && s[i] == '-' {
		i++
	}
	if i >= len(s) || s[i] < '0' || s[i] > '9' {
		return 0, false
	}
	if s[i] == '0' {
		i++
	} else {
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	}
	if i < len(s) && s[i] == '.' {
		i++
		if i >= len(s) || s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		if i >= len(s) || s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	}
	return i, true
}

func isHex4(s []byte) bool {
	if len(s) != 4 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
			return false
		}
	}
	return true
}

// toolCallNameKeys 是模型写工具名时用过的键。
var toolCallNameKeys = []string{"name", "tool", "tool_name", "function_name"}

// toolCallArgKeys 是模型写参数时用过的容器键，按优先级排：有多个时只取第一个能用的，不合并。
var toolCallArgKeys = []string{"arguments", "parameters", "input", "args"}

// toolCallMetaKeys 是平铺兜底时要跳过的非参数键。
var toolCallMetaKeys = []string{"function", "type", "id", "thought"}

// toolCallName 取围栏里的工具名，也认 {"function":{"name":…}} 嵌套。取不到返回空串。
func toolCallName(raw map[string]interface{}) string {
	for _, k := range toolCallNameKeys {
		if s, ok := raw[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	if fn, ok := raw["function"].(map[string]interface{}); ok {
		if s, ok := fn["name"].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// toolCallArgs 把围栏里的参数整理成 JSON 对象字符串，保证不是 "null"（OpenAI 客户端只收对象）。
// 依次认：容器键里的对象、容器键里二次编码的对象字符串、平铺在顶层的其余键；都没有给 "{}"。
func toolCallArgs(raw map[string]interface{}) string {
	if fn, ok := raw["function"].(map[string]interface{}); ok {
		if a, ok := argsObject(fn["arguments"]); ok {
			return a
		}
	}
	for _, k := range toolCallArgKeys {
		if a, ok := argsObject(raw[k]); ok {
			return a
		}
	}
	flat := map[string]interface{}{}
	for k, v := range raw {
		if slices.Contains(toolCallNameKeys, k) || slices.Contains(toolCallArgKeys, k) || slices.Contains(toolCallMetaKeys, k) {
			continue
		}
		flat[k] = v
	}
	if b, err := json.Marshal(flat); err == nil {
		return string(b)
	}
	return "{}"
}

// argsObject 接受对象，或内容是 JSON 对象的字符串；缺失、null、数组、标量都返回 false。
func argsObject(v interface{}) (string, bool) {
	var m map[string]interface{}
	switch t := v.(type) {
	case map[string]interface{}:
		m = t
	case string:
		trimmed := strings.TrimSpace(t)
		if json.Unmarshal([]byte(trimmed), &m) != nil || m == nil {
			m = nil
			if json.Unmarshal([]byte(repairToolJSON(trimmed)), &m) != nil || m == nil {
				return "", false
			}
		}
	default:
		return "", false
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "", false
	}
	return string(b), true
}

// parseToolChoice 解析 OpenAI 的 tool_choice。
// 返回 (mode, forcedName)：mode ∈ {"auto","none","required"}；
// forcedName 非空表示客户端点名了某个函数。
func parseToolChoice(tc interface{}) (string, string) {
	switch v := tc.(type) {
	case string:
		switch v {
		case "none", "required", "auto":
			return v, ""
		}
	case map[string]interface{}:
		// {"type":"function","function":{"name":"..."}}
		if f, ok := v["function"].(map[string]interface{}); ok {
			if n := getStr(f, "name"); n != "" {
				return "required", n
			}
		}
	}
	return "auto", ""
}

// PromptTooLongError 表示 prompt 超过了能读的上限，请求没发出去（或者上游嫌太大直接拒了）。
//
// 为什么是报错而不是照发：超了上游不报错。免费号 / 匿名从尾部静默截断，而最新消息拼在末尾，
// 被吃掉的正好是用户刚问的那句；付费号正文太大时整段提问被丢，只回一句问候。两种都是答非
// 所问的 200，客户端看不出来。
//
// 也不自己丢历史：那仍然是静默丢数据，只是换了个地方丢。报 context_length_exceeded 是
// OpenAI 兼容客户端认得的信号，agentic 客户端收到会自己压缩上下文再试。文案以
// "prompt is too long" 开头，跟 Anthropic 的超长报错同一个开头，转接 Claude Code 时也认得。
//
// 各条上限的实测见 context_file.go。
type PromptTooLongError struct {
	Kind      promptLimit
	Bytes     int
	Tokens    int  // 按 token 判的才有
	Budget    int  // 撞上的上限，单位跟着 Kind（字节或 token）
	HasCookie bool // 用的是登录号
	Tier      int  // 登录号的档位，0 = 没查到
}

// promptLimit 是 PromptTooLongError 撞上的是哪条上限，各有各的文案。
type promptLimit int

const (
	limitFreeContext      promptLimit = iota + 1 // 免费号 / 匿名的上下文（freeContextTokens）
	limitPaidContext                             // 付费号连附件的总量（paidContextTokens）
	limitInlineMax                               // 正文硬上限（promptInlineMaxBytes）
	limitUpstreamRejected                        // 发出去了，上游嫌太大直接拒（见 upstreamRejectedTooLarge），Budget 不用
)

const shortenHint = " Shorten the conversation, the system prompt, or the tool definitions."

func (e *PromptTooLongError) Error() string {
	switch e.Kind {
	case limitUpstreamRejected:
		return fmt.Sprintf("prompt is too long: the upstream rejected the %d-byte message as too large.", e.Bytes) + shortenHint
	case limitInlineMax:
		return fmt.Sprintf("prompt is too long: the message is %d bytes, over the %d-byte cap on a single message. "+
			"Past about 770,000 bytes the upstream drops the whole message without an error and replies "+
			"with a generic greeting, so this request is rejected instead.", e.Bytes, e.Budget) + shortenHint
	case limitPaidContext:
		return fmt.Sprintf("prompt is too long: about %d tokens > %d maximum. A paid Google account reads "+
			"about this much from the conversation attachment and silently stops after it, so this request "+
			"is rejected instead.", e.Tokens, e.Budget) + shortenHint
	}
	who := "anonymous requests"
	switch {
	case e.HasCookie && e.Tier == 0:
		who = "this Google account (its plan could not be checked, so the free-account limit was applied)"
	case e.HasCookie:
		who = "a free Google account"
	}
	msg := fmt.Sprintf("prompt is too long: about %d tokens > %d maximum for %s. Past that the upstream "+
		"silently drops the end of the prompt, which is where your latest message is, so this request is "+
		"rejected instead. Sending the history as an attachment does not help: attachments share the same budget.",
		e.Tokens, e.Budget, who)
	if !e.HasCookie {
		return msg + fmt.Sprintf(" A paid Google account cookie in the admin panel (Cookie pool) raises the limit to about "+
			"%d tokens; otherwise shorten the conversation, the system prompt, or the tool definitions.", paidContextTokens)
	}
	return msg + shortenHint
}
