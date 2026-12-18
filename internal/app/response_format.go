package app

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Prompt-level JSON output hints. Gemini web has no schema-enforcing response_format,
// so we prepend an explicit instruction and keep the client contract honest.
func jsonResponseInstruction(schema interface{}) string {
	if schema == nil {
		return "Respond only with a valid JSON object. Return no markdown fences, no commentary and no text outside the JSON."
	}
	b, err := json.Marshal(schema)
	if err != nil {
		return "Respond only with a valid JSON object. Return no markdown fences, no commentary and no text outside the JSON."
	}
	return "Respond only with a valid JSON value matching this JSON Schema. Return no markdown fences, no commentary and no text outside the JSON:\n" + string(b)
}

func prependSystemInstruction(messages []map[string]interface{}, instruction string) []map[string]interface{} {
	if strings.TrimSpace(instruction) == "" {
		return messages
	}
	out := make([]map[string]interface{}, 0, len(messages)+1)
	out = append(out, map[string]interface{}{"role": "system", "content": "[System instruction]: " + instruction})
	out = append(out, messages...)
	return out
}

func applyResponseFormat(req map[string]interface{}, messages []map[string]interface{}) ([]map[string]interface{}, error) {
	raw, ok := req["response_format"]
	if !ok || raw == nil {
		return messages, nil
	}
	rf, ok := raw.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("response_format must be an object")
	}
	switch strings.ToLower(getStr(rf, "type")) {
	case "", "text":
		return messages, nil
	case "json_object":
		return prependSystemInstruction(messages, jsonResponseInstruction(nil)), nil
	case "json_schema":
		var schema interface{}
		if js, ok := rf["json_schema"].(map[string]interface{}); ok {
			schema = js["schema"]
			if schema == nil {
				schema = js
			}
		} else {
			schema = rf["json_schema"]
		}
		return prependSystemInstruction(messages, jsonResponseInstruction(schema)), nil
	default:
		return nil, fmt.Errorf("unsupported response_format type %q", getStr(rf, "type"))
	}
}
