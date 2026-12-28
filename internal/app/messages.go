package app

import (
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
		var rawDefs []map[string]interface{}
		for _, tool := range tools {
			fn := tool
			if t, ok := tool["type"].(string); ok && t == "function" {
				if f, ok := tool["function"].(map[string]interface{}); ok {
					fn = f
				}
			}
			name := getStr(fn, "name")
			if name == "" {
				name = getStr(tool, "name")
			}
			if name == "" {
				continue
			}
			if forced != "" && name != forced {
				continue // 指定了函数名，其余不进 prompt
			}
			rawDefs = append(rawDefs, map[string]interface{}{
				"name":        name,
				"description": getStr(fn, "description"),
				"parameters":  fn["parameters"],
			})
		}
		defs := stripBuiltinResearchToolDefs(rawDefs, forced)
		if len(defs) > 0 {
			// 紧凑格式：带缩进时几十个工具的定义能多出一倍体积，更容易超过 max_prompt_bytes
			// 被转成附件（#109）。当 MCP / coding agent 传进几十个工具且 schema 超过 10KB 时，
			// 进一步压缩 JSON Schema 样板字段（保留参数名、类型、enum、union 与必填标记）。
			defsJSON, _ := json.Marshal(defs)
			if len(defs) >= 4 && len(defsJSON) > 10240 {
				if compact := compactToolDefsJSON(defs); len(compact) > 0 && len(compact) < len(defsJSON) {
					defsJSON = compact
				}
			}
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
		case "system", "developer":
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
	emit    func(string)
	buf     string // 还没判定完的尾巴
	sent    strings.Builder
	inFence bool
}

func newToolFenceGate(emit func(string)) *toolFenceGate {
	return &toolFenceGate{emit: emit}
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
	g.buf += delta
	for {
		if g.inFence {
			_, next, ok := toolFenceEnd(g.buf, false)
			if !ok {
				return // 围栏还没闭合，整段扣住
			}
			g.buf = g.buf[next:]
			g.inFence = false
			continue
		}
		if i := strings.Index(g.buf, toolFenceOpen); i >= 0 {
			g.send(g.buf[:i])
			g.buf = g.buf[i+len(toolFenceOpen):]
			g.inFence = true
			continue
		}
		keep := partialPrefixLen(g.buf, toolFenceOpen)
		g.send(g.buf[:len(g.buf)-keep])
		g.buf = g.buf[len(g.buf)-keep:]
		return
	}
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
	dec := json.NewDecoder(strings.NewReader(s))
	var v json.RawMessage
	err := dec.Decode(&v)
	switch {
	case err == nil:
		off := int(dec.InputOffset())
		rest := strings.TrimLeft(s[off:], " \t\r\n")
		if strings.HasPrefix(rest, toolFenceClose) {
			body = len(s) - len(rest)
			return body, body + len(toolFenceClose), true
		}
		if !final && strings.HasPrefix(toolFenceClose, rest) {
			return 0, 0, false
		}
		if j := strings.Index(s[off:], toolFenceClose); j >= 0 {
			return off + j, off + j + len(toolFenceClose), true
		}
		if !final {
			return 0, 0, false
		}
		return len(s), len(s), true
	case !final && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)):
		return 0, 0, false
	}
	for from := 0; ; {
		j := strings.Index(s[from:], toolFenceClose)
		if j < 0 {
			break
		}
		at := from + j
		if raw, _ := decodeToolCallBody(strings.TrimSpace(s[:at])); raw != nil {
			return at, at + len(toolFenceClose), true
		}
		from = at + len(toolFenceClose)
	}
	if !final {
		return 0, 0, false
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
	rest := normalizeXMLToolCallFences(text)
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
		raw = unwrapDeferredToolCall(raw)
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

// builtinResearchToolNames lists provider-side search/browsing pseudo-tools that
// coding agents (Codex, Claude Code, OpenAI Responses SDKs) sometimes declare
// alongside real local tools. Leaving them in the prompt causes Gemini models to
// emit non-executable pseudo-tool calls or drift into built-in web search instead
// of calling the caller's actual workspace tools. Namespaced MCP tools (e.g.
// "mcp__brave__web_search") contain separators and are never stripped.
var builtinResearchToolNames = map[string]bool{
	"google_search":           true,
	"google_search_retrieval": true,
	"googlesearch":            true,
	"web_search":              true,
	"web_search_preview":      true,
	"web_search_20250305":     true,
	"url_context":             true,
	"deep_research":           true,
}

func isBuiltinResearchToolName(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" || strings.ContainsAny(n, ".:/") || strings.Contains(n, "__") {
		return false
	}
	n = strings.ReplaceAll(n, "-", "_")
	return builtinResearchToolNames[n]
}

// stripBuiltinResearchToolDefs removes built-in research pseudo-tools only when
// the caller also supplied at least one real executable tool and did not
// explicitly force the research tool via tool_choice.
func stripBuiltinResearchToolDefs(defs []map[string]interface{}, forced string) []map[string]interface{} {
	if forced != "" || len(defs) <= 1 {
		return defs
	}
	kept := make([]map[string]interface{}, 0, len(defs))
	for _, d := range defs {
		if isBuiltinResearchToolName(getStr(d, "name")) {
			continue
		}
		kept = append(kept, d)
	}
	if len(kept) == 0 {
		return defs
	}
	return kept
}

// compactToolDefsJSON shrinks large MCP / OpenAI tool definition arrays (~70-80%)
// by stripping JSON Schema boilerplate while keeping every tool's name, concise
// description, parameter names, types, unions, enums, nested object keys, and
// required (*) markers.
func compactToolDefsJSON(defs []map[string]interface{}) []byte {
	type compactTool struct {
		Name        string            `json:"name"`
		Description string            `json:"description,omitempty"`
		Params      map[string]string `json:"params,omitempty"`
	}
	out := make([]compactTool, 0, len(defs))
	for _, d := range defs {
		ct := compactTool{
			Name:        getStr(d, "name"),
			Description: truncateCompactLine(getStr(d, "description"), 180),
		}
		if schema, ok := d["parameters"].(map[string]interface{}); ok {
			reqSet := schemaRequiredSet(schema)
			if props, ok := schema["properties"].(map[string]interface{}); ok && len(props) > 0 {
				ct.Params = make(map[string]string, len(props))
				keys := make([]string, 0, len(props))
				for k := range props {
					keys = append(keys, k)
				}
				slices.Sort(keys)
				for _, k := range keys {
					pMap, _ := props[k].(map[string]interface{})
					spec := compactSchemaType(pMap, 0)
					if reqSet[k] {
						spec += "*"
					}
					if desc := truncateCompactLine(getStr(pMap, "description"), 80); desc != "" {
						spec += " - " + desc
					}
					ct.Params[k] = spec
				}
			}
		}
		out = append(out, ct)
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil
	}
	return b
}

func schemaRequiredSet(schema map[string]interface{}) map[string]bool {
	set := map[string]bool{}
	switch req := schema["required"].(type) {
	case []interface{}:
		for _, v := range req {
			if s, ok := v.(string); ok && s != "" {
				set[s] = true
			}
		}
	case []string:
		for _, s := range req {
			if s != "" {
				set[s] = true
			}
		}
	}
	return set
}

func compactSchemaType(pMap map[string]interface{}, depth int) string {
	if pMap == nil {
		return "any"
	}
	pType := ""
	switch tv := pMap["type"].(type) {
	case string:
		pType = tv
	case []interface{}:
		var parts []string
		for _, v := range tv {
			if s, ok := v.(string); ok && s != "null" && s != "" {
				parts = append(parts, s)
			}
		}
		pType = strings.Join(parts, "|")
	}
	if pType == "" {
		for _, uKey := range []string{"anyOf", "oneOf"} {
			if list, ok := pMap[uKey].([]interface{}); ok && len(list) > 0 {
				var uTypes []string
				seen := map[string]bool{}
				for _, item := range list {
					bm, ok := item.(map[string]interface{})
					if !ok {
						continue
					}
					bt := getStr(bm, "type")
					if bt == "" || bt == "null" || seen[bt] {
						continue
					}
					seen[bt] = true
					uTypes = append(uTypes, bt)
				}
				if len(uTypes) > 0 {
					pType = strings.Join(uTypes, "|")
					break
				}
			}
		}
	}
	if pType == "" {
		if _, ok := pMap["properties"]; ok {
			pType = "object"
		} else if _, ok := pMap["items"]; ok {
			pType = "array"
		} else {
			pType = "any"
		}
	}
	if enumList, ok := pMap["enum"].([]interface{}); ok && len(enumList) > 0 {
		limit := len(enumList)
		if limit > 8 {
			limit = 8
		}
		vals := make([]string, 0, limit+1)
		for i := 0; i < limit; i++ {
			vals = append(vals, truncateCompactLine(fmt.Sprintf("%v", enumList[i]), 24))
		}
		if len(enumList) > limit {
			vals = append(vals, "...")
		}
		return fmt.Sprintf("%s[%s]", pType, strings.Join(vals, "|"))
	}
	if pType == "array" && depth < 2 {
		if items, ok := pMap["items"].(map[string]interface{}); ok {
			return fmt.Sprintf("array<%s>", compactSchemaType(items, depth+1))
		}
	}
	if pType == "object" && depth < 2 {
		if props, ok := pMap["properties"].(map[string]interface{}); ok && len(props) > 0 {
			reqSet := schemaRequiredSet(pMap)
			keys := make([]string, 0, len(props))
			for k := range props {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			limit := len(keys)
			if limit > 12 {
				limit = 12
			}
			fields := make([]string, 0, limit+1)
			for i := 0; i < limit; i++ {
				k := keys[i]
				label := k
				if reqSet[k] {
					label += "*"
				}
				if depth < 1 {
					if sub, ok := props[k].(map[string]interface{}); ok {
						if st := compactSchemaType(sub, depth+1); st != "" && st != "any" {
							label += ":" + st
						}
					}
				}
				fields = append(fields, label)
			}
			if len(keys) > limit {
				fields = append(fields, "...")
			}
			return "{" + strings.Join(fields, ",") + "}"
		}
	}
	return pType
}

func truncateCompactLine(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(s), " ")
	if maxRunes <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "..."
}

// normalizeXMLToolCallFences converts <tool_call>{...}</tool_call> XML tags
// emitted outside ```tool_call fences into standard ```tool_call fences so
// Gemini models that drift into XML tool tags mid-session still parse cleanly.
func normalizeXMLToolCallFences(text string) string {
	const xmlOpen, xmlClose = "<tool_call>", "</tool_call>"
	if !strings.Contains(text, xmlOpen) {
		return text
	}
	var out strings.Builder
	rest := text
	for {
		xmlIdx := strings.Index(rest, xmlOpen)
		if xmlIdx < 0 {
			out.WriteString(rest)
			break
		}
		fenceIdx := strings.Index(rest, toolFenceOpen)
		if fenceIdx >= 0 && fenceIdx < xmlIdx {
			afterFence := rest[fenceIdx+len(toolFenceOpen):]
			_, next, _ := toolFenceEnd(afterFence, true)
			out.WriteString(rest[:fenceIdx+len(toolFenceOpen)+next])
			rest = afterFence[next:]
			continue
		}
		afterOpen := rest[xmlIdx+len(xmlOpen):]
		closeIdx := strings.Index(afterOpen, xmlClose)
		if closeIdx < 0 {
			out.WriteString(rest)
			break
		}
		body := strings.TrimSpace(afterOpen[:closeIdx])
		out.WriteString(rest[:xmlIdx])
		out.WriteString(toolFenceOpen + "\n" + body + "\n" + toolFenceClose)
		rest = afterOpen[closeIdx+len(xmlClose):]
	}
	return out.String()
}

// unwrapDeferredToolCall unwraps MCP deferred-execution wrapper calls such as
// {"name":"DeferExecuteTool","arguments":{"tool_name":"X","arguments":{...}}}
// into a direct call to X when the model wraps an execution call instead of
// invoking the target tool directly.
func unwrapDeferredToolCall(raw map[string]interface{}) map[string]interface{} {
	name := strings.ToLower(strings.TrimSpace(toolCallName(raw)))
	if name != "deferexecutetool" && name != "defer_execute_tool" {
		return raw
	}
	argsStr := toolCallArgs(raw)
	var inner map[string]interface{}
	if err := json.Unmarshal([]byte(argsStr), &inner); err != nil || inner == nil {
		return raw
	}
	target := ""
	for _, k := range []string{"tool_name", "name", "tool", "function_name"} {
		if s := strings.TrimSpace(getStr(inner, k)); s != "" {
			target = s
			break
		}
	}
	if target == "" {
		return raw
	}
	unwrapped := map[string]interface{}{"name": target}
	for _, ak := range toolCallArgKeys {
		if v, exists := inner[ak]; exists {
			unwrapped["arguments"] = v
			return unwrapped
		}
	}
	unwrapped["arguments"] = map[string]interface{}{}
	return unwrapped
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

// repairToolJSON 修模型写工具调用 JSON 时的几种常见错，只在严格解析失败后调用：
//   - 字符串外面的引用标记删掉；字符串里面的不动（那是参数内容，严格解析本来就能过）
//   - 字符串里的裸换行 / 制表符等控制字符转义
//   - 字符串里的 \' 改成 '（JSON 没有这个转义，是照 JS / shell 习惯写的）
//   - 其余不合法的转义（\$、\x、不够 4 位十六进制的 \u）把反斜杠保留成字面值
func repairToolJSON(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 16)
	inStr := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !inStr {
			if c == '[' {
				if m := citeMarkerRe.FindString(s[i:]); m != "" {
					i += len(m) - 1
					continue
				}
			}
			if c == '"' {
				inStr = true
			}
			b.WriteByte(c)
			continue
		}
		switch {
		case c == '"':
			inStr = false
			b.WriteByte(c)
		case c == '\\':
			var n byte
			if i+1 < len(s) {
				n = s[i+1]
			}
			switch {
			case n != 0 && strings.IndexByte(`"\/bfnrt`, n) >= 0:
				b.WriteByte(c)
				b.WriteByte(n)
				i++
			case n == 'u' && i+6 <= len(s) && isHex4(s[i+2:i+6]):
				b.WriteString(s[i : i+6])
				i += 5
			case n == '\'':
				b.WriteByte('\'')
				i++
			default:
				b.WriteString(`\\`)
			}
		case c < 0x20:
			switch c {
			case '\n':
				b.WriteString(`\n`)
			case '\r':
				b.WriteString(`\r`)
			case '\t':
				b.WriteString(`\t`)
			default:
				fmt.Fprintf(&b, `\u%04x`, c)
			}
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func isHex4(s string) bool {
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
		if json.Unmarshal([]byte(strings.TrimSpace(t)), &m) != nil || m == nil {
			return "", false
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
