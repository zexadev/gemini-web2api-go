package app

import (
	"encoding/json"
	"fmt"
	"strings"
)

// responsesToMessages normalizes output items replayed through Responses input
// into the Chat message shape used by prompt building and conversation matching.
// One assistant turn can be replayed as several call/text items in either order.
func responsesToMessages(req map[string]interface{}) []map[string]interface{} {
	var messages []map[string]interface{}
	if instr := getStr(req, "instructions"); instr != "" {
		messages = append(messages, map[string]interface{}{"role": "system", "content": instr})
	}
	if input, ok := req["input"].(string); ok {
		return append(messages, map[string]interface{}{"role": "user", "content": input})
	}
	input, _ := req["input"].([]interface{})

	// Results normally omit the function name. Scan all calls first so a result
	// can resolve its call_id even if its call appears later in the input array.
	callNames := map[string]string{}
	for _, raw := range input {
		item, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		if getStr(item, "type") == "function_call" {
			callNames[responsesCallID(item)] = getStr(item, "name")
		}
		if getStr(item, "role") == "assistant" {
			parts, _ := item["content"].([]interface{})
			for _, rawPart := range parts {
				part, ok := rawPart.(map[string]interface{})
				if ok && getStr(part, "type") == "function_call" {
					callNames[responsesCallID(part)] = getStr(part, "name")
				}
			}
		}
	}

	callIndex := 0
	toolCall := func(item map[string]interface{}) interface{} {
		id := responsesCallID(item)
		if id == "" {
			id = fmt.Sprintf("call_%d", callIndex)
		}
		callIndex++
		args := getStr(item, "arguments")
		if args == "" {
			args = "{}"
			if value := item["arguments"]; value != nil {
				if _, isText := value.(string); !isText {
					if encoded, err := json.Marshal(value); err == nil {
						args = string(encoded)
					}
				}
			}
		}
		return map[string]interface{}{
			"id": id, "type": "function",
			"function": map[string]interface{}{"name": getStr(item, "name"), "arguments": args},
		}
	}
	appendAssistant := func(text string, calls []interface{}) {
		var assistant map[string]interface{}
		if len(messages) > 0 && getStr(messages[len(messages)-1], "role") == "assistant" {
			assistant = messages[len(messages)-1]
		} else {
			assistant = map[string]interface{}{"role": "assistant", "content": ""}
			messages = append(messages, assistant)
		}
		assistant["content"] = getStr(assistant, "content") + text
		if len(calls) > 0 {
			existing, _ := assistant["tool_calls"].([]interface{})
			assistant["tool_calls"] = append(existing, calls...)
		}
	}

	for _, raw := range input {
		if text, ok := raw.(string); ok {
			messages = append(messages, map[string]interface{}{"role": "user", "content": text})
			continue
		}
		item, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		switch getStr(item, "type") {
		case "reasoning":
			continue
		case "function_call":
			appendAssistant("", []interface{}{toolCall(item)})
			continue
		case "function_call_output":
			id, name := getStr(item, "call_id"), getStr(item, "name")
			if name == "" && id != "" {
				name = callNames[id]
			}
			messages = append(messages, responsesToolResult(item, id, name))
			continue
		case "", "message":
			// Ordinary input and replayed assistant message items are handled below.
		default:
			continue // Unknown output items are not empty user messages.
		}
		role := getStr(item, "role")
		if role == "assistant" {
			text := getStr(item, "content")
			var calls []interface{}
			parts, _ := item["content"].([]interface{})
			for _, rawPart := range parts {
				part, ok := rawPart.(map[string]interface{})
				if !ok {
					continue
				}
				switch getStr(part, "type") {
				case "output_text", "text", "input_text":
					text += getStr(part, "text")
				case "function_call":
					calls = append(calls, toolCall(part))
				}
			}
			appendAssistant(text, calls)
			continue
		}
		if role == "" {
			if _, hasContent := item["content"]; !hasContent {
				continue
			}
			role = "user"
		}
		messages = append(messages, map[string]interface{}{"role": role, "content": contentToString(item["content"])})
	}
	return messages
}

func responsesToolResult(item map[string]interface{}, id, name string) map[string]interface{} {
	content := responsesToolOutput(item["output"])
	message := map[string]interface{}{
		"role": "tool", "tool_call_id": id, "name": name, "content": content,
	}
	if hasToolResultError(item) {
		message["is_error"] = true
		if status := getStr(item, "status"); status != "" {
			message["status"] = status
		}
	}
	if text := strings.TrimSpace(contentToString(content)); strings.HasPrefix(text, "{") {
		var result map[string]interface{}
		if json.Unmarshal([]byte(text), &result) == nil && hasToolResultError(result) {
			message["is_error"] = true
			if status := getStr(result, "status"); status != "" && (getStr(message, "status") == "" || toolResultHasRestriction(result, "")) {
				message["status"] = status
			}
		}
	}
	return message
}

// Keep media parts in tool results available to the shared input validators
// and collector. Text-only results keep their existing representation.
func responsesToolOutput(content interface{}) interface{} {
	if parts, ok := content.([]interface{}); ok {
		for _, rawPart := range parts {
			part, _ := rawPart.(map[string]interface{})
			switch getStr(part, "type") {
			case "input_image", "image_url", "input_video", "video_url", "input_audio":
				return parts
			}
		}
	}
	text := contentToString(content)
	if text == "" && content != nil {
		if _, isText := content.(string); !isText {
			if encoded, err := json.Marshal(content); err == nil {
				return string(encoded)
			}
		}
	}
	return text
}

// Gemini receives one flat attachment list. Put the generated filenames in the
// originating tool result so the prompt can link each attachment to its call.
func collectResponsesImages(messages []map[string]interface{}) ([]pendingUpload, error) {
	toolAttachments := make(map[int][]string)
	media, err := collectMessageMedia(messages, func(source string, index, messageIndex int) (pendingUpload, error) {
		if getStr(messages[messageIndex], "role") != "tool" {
			return materializeImage(source, "", index)
		}
		if !strings.HasPrefix(source, "data:") {
			return pendingUpload{}, fmt.Errorf("tool result attachment %d: expected an inline data: URL", index)
		}
		return decodeDataURL(source, index)
	}, func(index int, filename string) {
		if getStr(messages[index], "role") == "tool" {
			toolAttachments[index] = append(toolAttachments[index], filename)
		}
	})
	if err != nil {
		return nil, err
	}
	for index, filenames := range toolAttachments {
		message := messages[index]
		parts, _ := message["content"].([]interface{})
		message["content"] = append(parts, map[string]interface{}{
			"type": "input_text", "text": "Attachments from this tool result: " + strings.Join(filenames, ", "),
		})
	}
	return media, nil
}

func responsesCallID(item map[string]interface{}) string {
	if id := getStr(item, "call_id"); id != "" {
		return id
	}
	return getStr(item, "id")
}
