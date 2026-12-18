package app

import (
	"net/http"
	"sort"
	"strings"
	"time"
)

// Anthropic-shaped model listing for Claude/Anthropic SDK clients.
// OpenAI clients keep the existing /v1/models shape; the request headers decide.
func wantsAnthropicModels(r *http.Request) bool {
	if strings.TrimSpace(r.Header.Get("anthropic-version")) != "" {
		return true
	}
	return strings.TrimSpace(r.Header.Get("x-api-key")) != "" && strings.TrimSpace(r.Header.Get("Authorization")) == ""
}

func anthropicModelObject(name string) map[string]interface{} {
	return map[string]interface{}{
		"type":         "model",
		"id":           name,
		"display_name": name,
		"created_at":   time.Unix(1700000000, 0).UTC().Format(time.RFC3339),
	}
}

func handleAnthropicModels(w http.ResponseWriter, r *http.Request) {
	all := availableModels()
	names := make([]string, 0, len(all))
	for n := range all {
		names = append(names, n)
	}
	sort.Strings(names)
	data := make([]interface{}, 0, len(names))
	for _, n := range names {
		data = append(data, anthropicModelObject(n))
	}
	first, last := "", ""
	if len(names) > 0 {
		first, last = names[0], names[len(names)-1]
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"data": data, "has_more": false, "first_id": first, "last_id": last,
	})
}

func writeAnthropicModelError(w http.ResponseWriter, status int, typ, msg string) {
	writeJSON(w, status, map[string]interface{}{
		"type": "error", "error": map[string]string{"type": typ, "message": msg},
	})
}

func handleModelByID(w http.ResponseWriter, r *http.Request, rawID string) {
	id := strings.TrimPrefix(strings.TrimSpace(rawID), "models/")
	name, c, err := resolveModel(id)
	if err != nil {
		if wantsAnthropicModels(r) {
			writeAnthropicModelError(w, http.StatusNotFound, "not_found_error", err.Error())
		} else {
			writeJSON(w, http.StatusNotFound, map[string]interface{}{"error": map[string]string{"message": err.Error(), "type": "invalid_request_error"}})
		}
		return
	}
	if wantsAnthropicModels(r) {
		writeJSON(w, http.StatusOK, anthropicModelObject(name))
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"id": name, "object": "model", "created": 1700000000, "owned_by": "google", "description": c.Desc,
	})
}
