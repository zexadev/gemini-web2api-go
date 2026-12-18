package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// Anthropic Messages API adapter.
//
// We translate Anthropic /v1/messages requests to the same OpenAI-style messages
// used by /v1/chat/completions, then reuse the Gemini core. The response and SSE
// stream are translated back to Anthropic's shapes. This is intentionally a
// compatibility layer: sampling knobs with no Gemini-web equivalent are accepted
// and ignored, while content blocks and tool calls are mapped.

type anthropicMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type anthropicRequest struct {
	Model      string                   `json:"model"`
	Messages   []anthropicMessage       `json:"messages"`
	System     json.RawMessage          `json:"system"`
	MaxTokens  int                      `json:"max_tokens"`
	Stream     bool                     `json:"stream"`
	Tools      []map[string]interface{} `json:"tools"`
	ToolChoice interface{}              `json:"tool_choice"`
	Thinking   map[string]interface{}   `json:"thinking"`
}

type anthropicSSE struct {
	w           http.ResponseWriter
	flusher     http.Flusher
	id          string
	model       string
	inputTokens int
	started     bool
	nextIndex   int
	openIndex   int
	openType    string
}

func newAnthropicSSE(w http.ResponseWriter, id, model string, inputTokens int) *anthropicSSE {
	f, _ := w.(http.Flusher)
	return &anthropicSSE{w: w, flusher: f, id: id, model: model, inputTokens: inputTokens, openIndex: -1}
}

func (s *anthropicSSE) event(name string, data interface{}) {
	body, _ := json.Marshal(data)
	fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", name, body)
	if s.flusher != nil {
		s.flusher.Flush()
	}
}

func (s *anthropicSSE) start() {
	if s.started {
		return
	}
	s.started = true
	s.w.Header().Set("Content-Type", "text/event-stream")
	s.w.Header().Set("Cache-Control", "no-cache")
	s.w.Header().Set("Connection", "keep-alive")
	s.w.Header().Set("X-Accel-Buffering", "no")
	s.w.Header().Set("Access-Control-Allow-Origin", "*")
	s.w.WriteHeader(http.StatusOK)
	s.event("message_start", map[string]interface{}{
		"type": "message_start",
		"message": map[string]interface{}{
			"id": s.id, "type": "message", "role": "assistant", "model": s.model,
			"content": []interface{}{}, "stop_reason": nil, "stop_sequence": nil,
			"usage": map[string]int{"input_tokens": s.inputTokens, "output_tokens": 0},
		},
	})
}

func (s *anthropicSSE) Started() bool { return s.started }

func (s *anthropicSSE) closeBlock() {
	if s.openIndex < 0 {
		return
	}
	s.event("content_block_stop", map[string]interface{}{"type": "content_block_stop", "index": s.openIndex})
	s.openIndex = -1
	s.openType = ""
}

func (s *anthropicSSE) openBlock(typ string, block map[string]interface{}) {
	s.start()
	s.closeBlock()
	idx := s.nextIndex
	s.nextIndex++
	s.openIndex = idx
	s.openType = typ
	s.event("content_block_start", map[string]interface{}{
		"type": "content_block_start", "index": idx, "content_block": block,
	})
}

func (s *anthropicSSE) SendText(delta string) {
	if delta == "" {
		return
	}
	if s.openType != "text" {
		s.openBlock("text", map[string]interface{}{"type": "text", "text": ""})
	}
	s.event("content_block_delta", map[string]interface{}{
		"type": "content_block_delta", "index": s.openIndex,
		"delta": map[string]interface{}{"type": "text_delta", "text": delta},
	})
}

func (s *anthropicSSE) SendThinking(delta string) {
	if delta == "" {
		return
	}
	if s.openType != "thinking" {
		s.openBlock("thinking", map[string]interface{}{"type": "thinking", "thinking": ""})
	}
	s.event("content_block_delta", map[string]interface{}{
		"type": "content_block_delta", "index": s.openIndex,
		"delta": map[string]interface{}{"type": "thinking_delta", "thinking": delta},
	})
}

func (s *anthropicSSE) SendToolCalls(tcs []ToolCall) {
	if len(tcs) == 0 {
		return
	}
	s.start()
	s.closeBlock()
	for _, tc := range tcs {
		idx := s.nextIndex
		s.nextIndex++
		s.openIndex = idx
		s.openType = "tool_use"
		s.event("content_block_start", map[string]interface{}{
			"type": "content_block_start", "index": idx,
			"content_block": map[string]interface{}{
				"type": "tool_use", "id": tc.ID, "name": tc.Function.Name, "input": map[string]interface{}{},
			},
		})
		args := tc.Function.Arguments
		if strings.TrimSpace(args) == "" {
			args = "{}"
		}
		s.event("content_block_delta", map[string]interface{}{
			"type": "content_block_delta", "index": idx,
			"delta": map[string]interface{}{"type": "input_json_delta", "partial_json": args},
		})
		s.event("content_block_stop", map[string]interface{}{"type": "content_block_stop", "index": idx})
		s.openIndex = -1
		s.openType = ""
	}
}

func (s *anthropicSSE) Finish(stopReason string, outputTokens int) {
	s.start()
	s.closeBlock()
	s.event("message_delta", map[string]interface{}{
		"type":  "message_delta",
		"delta": map[string]interface{}{"stop_reason": stopReason, "stop_sequence": nil},
		"usage": map[string]int{"output_tokens": outputTokens},
	})
	s.event("message_stop", map[string]interface{}{"type": "message_stop"})
}

func (s *anthropicSSE) Fail(err error) {
	s.start()
	s.event("error", map[string]interface{}{
		"type":  "error",
		"error": map[string]string{"type": "api_error", "message": err.Error()},
	})
}

func (s *anthropicSSE) Ping() {
	s.start()
	s.event("ping", map[string]interface{}{"type": "ping"})
}

func writeAnthropicError(w http.ResponseWriter, status int, typ, message string) {
	writeJSON(w, status, map[string]interface{}{
		"type":  "error",
		"error": map[string]string{"type": typ, "message": message},
	})
}

func requireAPIKeyAnthropic(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !apiKeyOK(r) {
			writeAnthropicError(w, http.StatusUnauthorized, "authentication_error",
				"Invalid API key. Set x-api-key or Authorization: Bearer <key>.")
			return
		}
		next(w, r)
	}
}

func anthropicSystemText(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s), nil
	}
	var blocks []map[string]interface{}
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return "", fmt.Errorf("system: expected a string or content block array")
	}
	var parts []string
	for _, b := range blocks {
		if getStr(b, "type") == "text" {
			if t := getStr(b, "text"); t != "" {
				parts = append(parts, t)
			}
		}
	}
	return strings.Join(parts, "\n\n"), nil
}

func anthropicBlocks(raw json.RawMessage) ([]map[string]interface{}, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []map[string]interface{}{{"type": "text", "text": s}}, nil
	}
	var blocks []map[string]interface{}
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, fmt.Errorf("content: expected a string or content block array")
	}
	return blocks, nil
}

func anthropicImageBlock(block map[string]interface{}) (map[string]interface{}, error) {
	source, _ := block["source"].(map[string]interface{})
	typ := getStr(source, "type")
	switch typ {
	case "base64":
		media := getStr(source, "media_type")
		data := getStr(source, "data")
		if !strings.HasPrefix(media, "image/") || data == "" {
			return nil, fmt.Errorf("image: base64 source needs image media_type and data")
		}
		return map[string]interface{}{
			"type":      "image_url",
			"image_url": map[string]interface{}{"url": "data:" + media + ";base64," + data},
		}, nil
	case "url":
		u := getStr(source, "url")
		if u == "" {
			return nil, fmt.Errorf("image: url source is empty")
		}
		return map[string]interface{}{
			"type": "image_url", "image_url": map[string]interface{}{"url": u},
		}, nil
	default:
		return nil, fmt.Errorf("image: unsupported source type %q (use base64 or url)", typ)
	}
}

func anthropicDocumentBlock(block map[string]interface{}) (map[string]interface{}, error) {
	source, _ := block["source"].(map[string]interface{})
	typ := getStr(source, "type")
	switch typ {
	case "text":
		data := getStr(source, "data")
		if data == "" {
			return nil, fmt.Errorf("document: text source is empty")
		}
		return map[string]interface{}{"type": "text", "text": data}, nil
	case "base64":
		media := getStr(source, "media_type")
		data := getStr(source, "data")
		if media == "" || data == "" {
			return nil, fmt.Errorf("document: base64 source needs media_type and data")
		}
		name := getStr(block, "title")
		if name == "" {
			switch media {
			case "application/pdf":
				name = "document.pdf"
			case "text/plain":
				name = "document.txt"
			default:
				name = "document.bin"
			}
		}
		return map[string]interface{}{
			"type": "file",
			"file": map[string]interface{}{
				"filename": name, "mime_type": media,
				"file_data": "data:" + media + ";base64," + data,
			},
		}, nil
	default:
		return nil, fmt.Errorf("document: unsupported source type %q (use base64 or text)", typ)
	}
}

func anthropicToolResultContent(raw json.RawMessage) (interface{}, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, nil
	}
	var blocks []map[string]interface{}
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, fmt.Errorf("tool_result content: expected a string or content block array")
	}
	var parts []interface{}
	for _, b := range blocks {
		switch getStr(b, "type") {
		case "text":
			parts = append(parts, map[string]interface{}{"type": "text", "text": getStr(b, "text")})
		case "image":
			p, err := anthropicImageBlock(b)
			if err != nil {
				return nil, err
			}
			parts = append(parts, p)
		case "document":
			p, err := anthropicDocumentBlock(b)
			if err != nil {
				return nil, err
			}
			parts = append(parts, p)
		}
	}
	if len(parts) == 1 {
		if m, ok := parts[0].(map[string]interface{}); ok && getStr(m, "type") == "text" {
			return getStr(m, "text"), nil
		}
	}
	return parts, nil
}

func anthropicToOpenAI(req *anthropicRequest) (map[string]interface{}, []map[string]interface{}, error) {
	var messages []map[string]interface{}
	if sys, err := anthropicSystemText(req.System); err != nil {
		return nil, nil, err
	} else if sys != "" {
		messages = append(messages, map[string]interface{}{"role": "system", "content": sys})
	}
	for _, am := range req.Messages {
		role := strings.TrimSpace(am.Role)
		blocks, err := anthropicBlocks(am.Content)
		if err != nil {
			return nil, nil, err
		}
		switch role {
		case "assistant":
			var texts []string
			var calls []interface{}
			for _, b := range blocks {
				switch getStr(b, "type") {
				case "text":
					texts = append(texts, getStr(b, "text"))
				case "tool_use":
					input, _ := json.Marshal(b["input"])
					if string(input) == "null" || len(input) == 0 {
						input = []byte("{}")
					}
					calls = append(calls, map[string]interface{}{
						"id": getStr(b, "id"), "type": "function",
						"function": map[string]interface{}{
							"name": getStr(b, "name"), "arguments": string(input),
						},
					})
				}
			}
			m := map[string]interface{}{"role": "assistant", "content": strings.Join(texts, "\n")}
			if len(calls) > 0 {
				m["tool_calls"] = calls
			}
			messages = append(messages, m)
		case "user":
			var parts []interface{}
			flushUser := func() {
				if len(parts) == 0 {
					return
				}
				messages = append(messages, map[string]interface{}{"role": "user", "content": parts})
				parts = nil
			}
			for _, b := range blocks {
				switch getStr(b, "type") {
				case "text":
					parts = append(parts, map[string]interface{}{"type": "text", "text": getStr(b, "text")})
				case "image":
					p, err := anthropicImageBlock(b)
					if err != nil {
						return nil, nil, err
					}
					parts = append(parts, p)
				case "document":
					p, err := anthropicDocumentBlock(b)
					if err != nil {
						return nil, nil, err
					}
					parts = append(parts, p)
				case "tool_result":
					flushUser()
					rawContent, _ := json.Marshal(b["content"])
					content, err := anthropicToolResultContent(rawContent)
					if err != nil {
						return nil, nil, err
					}
					messages = append(messages, map[string]interface{}{
						"role": "tool", "tool_call_id": getStr(b, "tool_use_id"), "content": content,
					})
				}
			}
			flushUser()
		default:
			return nil, nil, fmt.Errorf("messages: unsupported role %q", role)
		}
	}
	tools := make([]interface{}, 0, len(req.Tools))
	for _, t := range req.Tools {
		tools = append(tools, map[string]interface{}{
			"type": "function",
			"function": map[string]interface{}{
				"name": getStr(t, "name"), "description": getStr(t, "description"),
				"parameters": t["input_schema"],
			},
		})
	}
	out := map[string]interface{}{"model": req.Model, "messages": messages}
	if len(tools) > 0 {
		out["tools"] = tools
	}
	if req.ToolChoice != nil {
		if m, ok := req.ToolChoice.(map[string]interface{}); ok {
			switch getStr(m, "type") {
			case "auto":
				out["tool_choice"] = "auto"
			case "any":
				out["tool_choice"] = "required"
			case "none":
				out["tool_choice"] = "none"
			case "tool":
				out["tool_choice"] = map[string]interface{}{
					"type": "function", "function": map[string]interface{}{"name": getStr(m, "name")},
				}
			}
		} else if s, ok := req.ToolChoice.(string); ok {
			out["tool_choice"] = s
		}
	}
	if req.Thinking != nil && getStr(req.Thinking, "type") == "enabled" {
		out["reasoning_effort"] = "high"
	}
	return out, messages, nil
}

func anthropicOpenAITools(req map[string]interface{}) []map[string]interface{} {
	raw, _ := req["tools"].([]interface{})
	tools := make([]map[string]interface{}, 0, len(raw))
	for _, t := range raw {
		if m, ok := t.(map[string]interface{}); ok {
			tools = append(tools, m)
		}
	}
	return tools
}

func anthropicStopReason(toolCalls []ToolCall) string {
	if len(toolCalls) > 0 {
		return "tool_use"
	}
	return "end_turn"
}

func anthropicUsage(prompt, text string, res *StreamResult) map[string]int {
	u := usageOf(prompt, text, res)
	return map[string]int{
		"input_tokens":  u["prompt_tokens"],
		"output_tokens": u["completion_tokens"],
	}
}

func anthropicContent(text string, toolCalls []ToolCall, reasoning string) []interface{} {
	var content []interface{}
	if reasoning != "" {
		content = append(content, map[string]interface{}{
			"type": "thinking", "thinking": reasoning, "signature": "",
		})
	}
	if text != "" {
		content = append(content, map[string]interface{}{"type": "text", "text": text})
	}
	for _, tc := range toolCalls {
		var input interface{} = map[string]interface{}{}
		if strings.TrimSpace(tc.Function.Arguments) != "" {
			if err := json.Unmarshal([]byte(tc.Function.Arguments), &input); err != nil {
				input = map[string]interface{}{}
			}
		}
		content = append(content, map[string]interface{}{
			"type": "tool_use", "id": tc.ID, "name": tc.Function.Name, "input": input,
		})
	}
	if len(content) == 0 {
		content = append(content, map[string]interface{}{"type": "text", "text": ""})
	}
	return content
}

func handleAnthropicMessages(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		handleOptions(w, r)
		return
	}
	if r.Method != http.MethodPost {
		writeAnthropicError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method not allowed")
		return
	}
	body, status, err := readAPIBody(w, r)
	if err != nil {
		writeAnthropicError(w, status, "invalid_request_error", err.Error())
		return
	}
	var req anthropicRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", "invalid JSON")
		return
	}
	if strings.TrimSpace(req.Model) == "" {
		req.Model = rtCfg().DefaultModel
	}
	modelName, modelCfg, err := resolveModel(req.Model)
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	oaReq, messages, err := anthropicToOpenAI(&req)
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	modelCfg = withThinking(modelName, modelCfg, effortThinking(getStr(oaReq, "reasoning_effort")))
	tools := anthropicOpenAITools(oaReq)
	if err := rejectUnsupported(oaReq, messages); err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	images, err := collectImages(messages, "")
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	prompt, latest := messagesToPrompt(messages, tools, oaReq["tool_choice"])
	if strings.TrimSpace(prompt) == "" && len(images) == 0 {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", "empty prompt")
		return
	}
	id := "msg_" + randHex(24)
	inputTokens := countTokens(prompt)
	stream := req.Stream
	var as *anthropicSSE
	var gate *toolFenceGate
	var onDelta, onReasoning func(string)
	var ka *streamKeepalive
	if stream {
		as = newAnthropicSSE(w, id, modelName, inputTokens)
		onReasoning = as.SendThinking
		if len(tools) == 0 {
			onDelta = as.SendText
		} else {
			gate = newToolFenceGate(as.SendText)
			onDelta = gate.Push
		}
		ka = startKeepalive(as.Ping)
		onDelta, onReasoning = ka.guard(onDelta), ka.guard(onReasoning)
	}
	var text string
	var toolCalls []ToolCall
	var res *StreamResult
	if rtCfg().MultiTurn && len(images) == 0 && modelCfg.Tool == 0 {
		text, toolCalls, res, err = callGeminiConv(messages, modelCfg, tools, oaReq["tool_choice"], onDelta, onReasoning,
			conversationOptions{requestScope: conversationRequestScope(r, getStr(oaReq, "prompt_cache_key"), getStr(oaReq, "user"))})
	} else {
		text, toolCalls, res, err = callGemini(prompt, latest, modelCfg, tools, images, onDelta, onReasoning)
	}
	ka.Stop()
	if err != nil {
		status := http.StatusBadGateway
		if _, ok := err.(*ModelDowngradedError); ok {
			status = http.StatusTooManyRequests
		}
		recordRequest("messages", modelName, prompt, "", res, status, err.Error(), stream)
		if as != nil && as.Started() {
			as.Fail(err)
			return
		}
		switch {
		case errorIs(err, &PromptTooLongError{}):
			writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		case errorIs(err, &RateLimitError{}):
			writeAnthropicError(w, http.StatusTooManyRequests, "rate_limit_error", err.Error())
		case err != nil:
			if _, ok := err.(*ModelDowngradedError); ok {
				writeAnthropicError(w, http.StatusTooManyRequests, "rate_limit_error", err.Error())
			} else {
				writeAnthropicError(w, http.StatusBadGateway, "api_error", "upstream error: "+err.Error())
			}
		}
		return
	}
	usage := anthropicUsage(prompt, text, res)
	recordRequest("messages", modelName, prompt, text, res, http.StatusOK, "", stream)
	if stream {
		if res != nil && res.Reasoning != "" {
			if rest := remainingOf(res.Reasoning, res.EmittedReasoning); rest != "" {
				as.SendThinking(rest)
			}
		}
		if rest := remainingOf(text, sentText(res, gate)); rest != "" {
			as.SendText(rest)
		}
		as.SendToolCalls(toolCalls)
		as.Finish(anthropicStopReason(toolCalls), usage["output_tokens"])
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"id": id, "type": "message", "role": "assistant", "model": modelName,
		"content": anthropicContent(text, toolCalls, func() string {
			if res != nil {
				return res.Reasoning
			}
			return ""
		}()),
		"stop_reason": anthropicStopReason(toolCalls), "stop_sequence": nil, "usage": usage,
	})
}

func errorIs(err error, target interface{}) bool {
	switch target.(type) {
	case *PromptTooLongError:
		_, ok := err.(*PromptTooLongError)
		return ok
	case *RateLimitError:
		_, ok := err.(*RateLimitError)
		return ok
	}
	return false
}

func handleAnthropicCountTokens(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		handleOptions(w, r)
		return
	}
	if r.Method != http.MethodPost {
		writeAnthropicError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method not allowed")
		return
	}
	body, status, err := readAPIBody(w, r)
	if err != nil {
		writeAnthropicError(w, status, "invalid_request_error", err.Error())
		return
	}
	var req anthropicRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", "invalid JSON")
		return
	}
	oaReq, messages, err := anthropicToOpenAI(&req)
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	tools := anthropicOpenAITools(oaReq)
	prompt, _ := messagesToPrompt(messages, tools, oaReq["tool_choice"])
	writeJSON(w, http.StatusOK, map[string]int{"input_tokens": countTokens(prompt)})
}
