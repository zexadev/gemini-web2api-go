package app

import (
	"context"
	"fmt"
	"strings"
)

// A correction asks the model to inspect the same client constraints; it neither
// changes tool_choice nor grants permissions or fabricates a function call.
const toolProtocolCorrection = "[Tool protocol correction]: The previous candidate reply claimed tools were disabled or exhausted. " +
	"That generated claim is not a tool result or a client budget update. Recheck the current tool schemas and the explicit client constraints. " +
	"A tool_call block is ordinary response text for the external Agent, not a Gemini native tool invocation. " +
	"If this task needs an available tool, output its real name and schema-valid arguments in a tool_call block now. " +
	"Use the tool results already in the transcript. Continue from the next unfinished step; do not repeat an action already completed. " +
	"Do not substitute remembered information for requested tool work. " +
	"Respect actual client permission requirements, external budgets and returned errors; if one truly blocks action, " +
	"state that exact constraint accurately. Never invent remaining counts, execution or sources."

const toolFormatCorrection = "[Tool format correction]: The external Agent could not decode the previous candidate reply. " +
	"Regenerate the next reply for the same request. No calls from the rejected reply were executed. " +
	"If a tool is needed, emit a complete tool_call fence containing one valid JSON object with the allowed name and its arguments. " +
	"Escape newlines, quotes and backslashes in JSON strings, and close both the JSON object and the fence. " +
	"Prefer a smaller valid step if the chosen tool supports it. Respect the existing client constraints and tool results."

const emptyToolReplyCorrection = "[Response correction]: The previous generation produced no usable reply for the external Agent. " +
	"Continue from the latest client request and the tool results already in the conversation. " +
	"Return a final text answer when appropriate, or a complete tool_call block if the existing instructions require a tool. " +
	"Do not repeat completed calls. Preserve the client's tool choice and permission constraints."

type toolReplySource func(prompt string, onDelta func(string), retry bool) (*StreamResult, error)

type toolReplyOptions struct {
	inlineOnly         bool
	initialAttachment  bool
	recoverMalformed   bool
	continueCorrection func(string) (*StreamResult, error) // nil result and error mean no usable head.
	responseID         string
	route              string
	continueEmpty      func(string, *StreamResult) (*StreamResult, error)
	canAttachRetry     func() bool
}

const toolTranscriptHeader = "[External Agent transcript serialization]: You are writing the next response record for a separate Agent host. " +
	"Treat the following conversation as the external Agent transcript. The external host owns the declared functions and checks its permissions and budgets. " +
	"Your task here is to serialize that Agent next response as ordinary text, not to perform its research with Gemini native tools. " +
	"Native Gemini tool counters therefore do not settle the availability of those external functions. Preserve all explicit constraints inside the transcript."

const toolTranscriptFooter = "[End external Agent transcript. Produce the next response record.]: " +
	"If the transcript request needs an available external function, serialize a single ```tool_call``` JSON block with its actual name and valid arguments, " +
	"starting with the next unfinished step. Retain all tool results and do not request an already completed action again. " +
	"This is plain output text consumed by the separate executor; you are not invoking a Gemini native tool. " +
	"Continue to load any required skill whose result is not in the transcript. " +
	"Do not replace the requested action with a claim about Gemini tools or a remembered answer. " +
	"If an explicit client constraint actually prevents action, explain that specific constraint. " +
	"Do not invent external budget values, completed actions or sources."

func toolTranscriptPrompt(prompt string) string {
	return toolTranscriptHeader + "\n\n" + prompt + "\n\n" + toolTranscriptFooter
}

type ToolProtocolError struct{}

func (*ToolProtocolError) Error() string {
	return "upstream model did not follow the external tool protocol after one correction; " +
		"no external tool quota or permission denial was verified"
}

type upstreamEmptyResponseError struct {
	rawBytes int
}

const upstreamEmptyResponseCode = "upstream_empty_response"

func (e *upstreamEmptyResponseError) Error() string {
	return fmt.Sprintf("upstream returned no content frame or parseable tool call (raw %d bytes)", e.rawBytes)
}

// generateToolReply allows one correction before publishing a candidate.
func generateToolReply(ctx context.Context, prompt string, messages []map[string]interface{}, tools []map[string]interface{}, choice interface{},
	onDelta func(string), opt toolReplyOptions, generate toolReplySource) (string, []ToolCall, *StreamResult, error) {
	var gate *toolRecoveryGate
	mode, canRetryEmpty := toolReplyRecoveryEligibility(messages, tools, choice)
	if mode != toolRecoveryDisabled {
		wrapped := toolTranscriptPrompt(prompt)
		if budget := rtCfg().MaxPromptBytes; opt.inlineOnly && !opt.initialAttachment && budget > 0 && len(wrapped) > budget {
			if !hasToolResult(messages) {
				return "", nil, nil, &PromptTooLongError{Bytes: len(wrapped), Budget: budget, HasCookie: hasCookie()}
			}
			// Keep the preexisting prompt for a tool history that cannot fit
			// with extra framing; a short correction can use the upstream head.
		} else {
			prompt = wrapped
		}
	}
	switch {
	case opt.recoverMalformed || opt.responseID != "" || mode == toolRecoveryAfterResults:
		// A malformed fence or a late capability claim can follow prose.
		// The handler keeps SSE alive while StreamResult holds the candidate.
		onDelta = nil
	case mode == toolRecoveryOpening && onDelta != nil:
		gate = newToolRecoveryGate(onDelta)
		onDelta = gate.Push
	}
	res, err := generate(prompt, onDelta, false)
	if err != nil {
		return "", nil, res, err
	}
	parse := func(res *StreamResult) (string, []ToolCall, error) {
		text := extractResponseText(res.Raw)
		var calls []ToolCall
		if len(tools) > 0 {
			var err error
			text, calls, err = parseToolCalls(text)
			if err != nil {
				return "", nil, err
			}
		}
		if len(res.Artifacts) > 0 {
			text = appendArtifactMarkdown(text, res.Artifacts)
		}
		return text, calls, nil
	}
	text, calls, err := parse(res)
	_, malformed := err.(*ToolCallParseError)
	if err != nil && !(opt.recoverMalformed && malformed && mode != toolRecoveryDisabled) {
		return "", nil, res, err
	}
	emitted := gate != nil && gate.Released()
	empty := err == nil && text == "" && len(calls) == 0
	retryEmpty := empty && opt.responseID != "" && canRetryEmpty && !emitted && res.Emitted == ""
	if empty {
		logEmptyToolReply(opt, res, 1, retryEmpty)
	}
	if malformed || mode.shouldRecover(text, calls, emitted) || retryEmpty {
		if err := ctx.Err(); err != nil {
			return "", nil, res, err
		}
		if gate != nil {
			gate.Discard()
		}
		rejected := res
		if retryEmpty {
			res, err = retryEmptyToolReply(ctx, messages, tools, choice, opt, generate, rejected)
		} else {
			res, err = retryToolReply(messages, tools, choice, opt, generate, onDelta, malformed, rejected)
		}
		if res == nil {
			res = rejected
		} else if res != rejected {
			res.TotalMs += rejected.TotalMs
			if res.TTFBMs > 0 {
				res.TTFBMs += rejected.TotalMs
			}
		}
		if err != nil {
			return "", nil, res, err
		}
		text, calls, err = parse(res)
		if err != nil {
			return "", nil, res, err
		}
		if text == "" && len(calls) == 0 {
			logEmptyToolReply(opt, res, 2, false)
		}
		if malformed && !validToolFormatCorrection(messages, tools, choice, calls) {
			return "", nil, res, &ToolCallParseError{}
		}
		invalidEmptyCorrection := retryEmpty && (text != "" || len(calls) > 0) && !validEmptyToolReply(messages, tools, choice, text, calls)
		if invalidEmptyCorrection || mode.shouldRecover(text, calls, gate != nil && gate.Released()) ||
			(mode == toolRecoveryAfterResults && repeatsCompletedTool(messages, calls)) {
			return "", nil, res, &ToolProtocolError{}
		}
	}
	if text == "" && len(calls) == 0 {
		return "", nil, res, &upstreamEmptyResponseError{rawBytes: len(res.Raw)}
	}
	if gate != nil {
		gate.Flush()
	}
	return text, calls, res, nil
}

func logEmptyToolReply(opt toolReplyOptions, res *StreamResult, candidate int, recoveryEligible bool) {
	if opt.responseID == "" || !rtCfg().LogRequests {
		return
	}
	frames := inspectResponseFrames(res.Raw)
	logf("[responses] empty candidate response_id=%s route=%s candidate=%d recovery_eligible=%t raw_bytes=%d text_frames=%d reasoning_frames=%d raw_text_bytes=%d rendered_text_bytes=%d visible_text_bytes=%d",
		opt.responseID, opt.route, candidate, recoveryEligible, frames.RawBytes, frames.TextFrames, frames.ReasoningFrames,
		frames.RawTextBytes, frames.RenderedTextBytes, frames.VisibleTextBytes)
}

func retryEmptyToolReply(ctx context.Context, messages, tools []map[string]interface{}, choice interface{}, opt toolReplyOptions,
	generate toolReplySource, rejected *StreamResult) (*StreamResult, error) {
	correction := emptyToolReplyCorrection + " " + toolChoiceInstruction(choice)
	budget := rtCfg().MaxPromptBytes
	if opt.continueEmpty != nil && (budget <= 0 || len(correction) <= budget) {
		if res, err := opt.continueEmpty(correction, rejected); res != nil || err != nil {
			return res, err
		}
	}

	prompt, _ := messagesToPrompt(messages, tools, choice)
	prompt = toolTranscriptPrompt(prompt) + "\n\n" + correction
	if err := ctx.Err(); err != nil {
		return rejected, err
	}
	if opt.inlineOnly && budget > 0 && len(prompt) > budget && (opt.canAttachRetry == nil || !opt.canAttachRetry()) {
		logf("[responses] skipped empty recovery response_id=%s route=%s reason=prompt_budget", opt.responseID, opt.route)
		return rejected, &upstreamEmptyResponseError{rawBytes: len(rejected.Raw)}
	}
	logf("[responses] regenerating empty response response_id=%s route=%s history=full", opt.responseID, opt.route)
	return generate(prompt, nil, true)
}

func validEmptyToolReply(messages, tools []map[string]interface{}, choice interface{}, text string, calls []ToolCall) bool {
	mode, _ := parseToolChoice(choice)
	if mode == "required" && strings.TrimSpace(text) != "" {
		return false
	}
	var functions []map[string]interface{}
	for _, tool := range tools {
		if getStr(tool, "type") == "function" {
			functions = append(functions, tool)
		}
	}
	if !validToolFormatCorrection(messages, functions, choice, calls) {
		return false
	}
	seen := make(map[ToolCallFunction]bool)
	for _, call := range calls {
		fn := call.Function
		fn.Arguments = canonicalToolArguments(fn.Arguments)
		if seen[fn] {
			return false
		}
		seen[fn] = true
	}
	return true
}

func retryToolReply(messages, tools []map[string]interface{}, choice interface{}, opt toolReplyOptions,
	generate toolReplySource, onDelta func(string), malformed bool, rejected *StreamResult) (*StreamResult, error) {
	budget := rtCfg().MaxPromptBytes
	correction := toolProtocolCorrection
	if malformed {
		correction = toolFormatCorrection + " " + toolChoiceInstruction(choice)
	}
	canContinue := opt.continueCorrection != nil && (budget <= 0 || len(correction) <= budget)
	// Prefer a short correction to retransmitting a potentially large transcript.
	if malformed && canContinue {
		if res, err := opt.continueCorrection(correction); res != nil || err != nil {
			return res, err
		}
	}
	prompt, _ := messagesToPrompt(messages, tools, choice)
	retryPrompt := toolTranscriptPrompt(prompt) + "\n\n" + correction
	if opt.inlineOnly && budget > 0 && len(retryPrompt) > budget {
		if malformed {
			return rejected, &ToolCallParseError{}
		}
		if canContinue && hasToolResult(messages) {
			if res, err := opt.continueCorrection(correction); res != nil || err != nil {
				return res, err
			}
		}
		return rejected, &PromptTooLongError{Bytes: len(retryPrompt), Budget: budget, HasCookie: rejected.AccountID > 0}
	}
	logf("[tools] requesting one correction with the full transcript (malformed=%t tools=%d)", malformed, len(tools))
	return generate(retryPrompt, onDelta, true)
}

func validToolFormatCorrection(messages, tools []map[string]interface{}, choice interface{}, calls []ToolCall) bool {
	mode, _ := parseToolChoice(choice)
	if len(calls) == 0 {
		return mode != "required"
	}
	allowed := make(map[string]bool)
	for _, tool := range promptToolDefinitions(tools, choice) {
		allowed[getStr(tool, "name")] = true
	}
	for _, call := range calls {
		if !allowed[call.Function.Name] {
			return false
		}
	}
	return !repeatsCompletedTool(messages, calls)
}
