package app

import (
	"encoding/base64"
	"fmt"
	"strings"
)

func transcribeAudioToolDef() map[string]interface{} {
	return map[string]interface{}{
		"name": "transcribe_audio",
		"description": "Transcribe an audio clip with Google Gemini. Supply base64 audio " +
			"(wav/mp3/etc) and optional language/context. Needs a signed-in account.",
		"inputSchema": map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"audio_base64": map[string]interface{}{"type": "string", "description": "Base64 audio bytes."},
				"mime_type":    map[string]interface{}{"type": "string", "description": "Audio MIME type, e.g. audio/wav or audio/mpeg."},
				"filename":     map[string]interface{}{"type": "string", "description": "Optional original filename (used to infer MIME)."},
				"language":     map[string]interface{}{"type": "string", "description": "Optional language hint."},
				"prompt":       map[string]interface{}{"type": "string", "description": "Optional context hint."},
				"model":        map[string]interface{}{"type": "string", "description": "Optional Gemini model name."},
			},
			"required": []interface{}{"audio_base64"},
		},
	}
}

func mcpTranscribeAudio(args map[string]interface{}) (map[string]interface{}, error) {
	rawB64 := strings.TrimSpace(getStr(args, "audio_base64"))
	if rawB64 == "" {
		return nil, fmt.Errorf("audio_base64 is required")
	}
	if strings.Contains(rawB64, ",") && strings.HasPrefix(rawB64, "data:") {
		rawB64 = rawB64[strings.IndexByte(rawB64, ',')+1:]
	}
	data, err := base64.StdEncoding.DecodeString(rawB64)
	if err != nil || len(data) == 0 {
		return nil, fmt.Errorf("audio_base64 is not valid base64")
	}
	if len(data) > maxFileBytes {
		return nil, fmt.Errorf("audio exceeds the %d MiB limit", maxFileBytes>>20)
	}
	filename := strings.TrimSpace(getStr(args, "filename"))
	mime := strings.TrimSpace(getStr(args, "mime_type"))
	if mime == "" {
		mime = strings.TrimSpace(getStr(args, "format"))
		if mime == "wav" || mime == "mp3" {
			mime = map[string]string{"wav": "audio/wav", "mp3": "audio/mpeg"}[mime]
			if filename == "" {
				filename = "audio." + strings.TrimPrefix(mime, "audio/")
			}
		}
	}
	mt, err := resolveFileMIME(filename, mime, data)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(mt, "audio/") {
		return nil, fmt.Errorf("audio must be audio/* (got %s)", mt)
	}
	if filename == "" {
		filename = "audio" + inlineFileName(mt)
	}
	upload := pendingUpload{Data: data, Name: filename, Mime: mt, Kind: 4}
	text, res, err := audioTranscribeCall(getStr(args, "model"), "transcribe", getStr(args, "language"), getStr(args, "prompt"), "text", upload)
	if err != nil {
		_ = res
		return nil, err
	}
	return map[string]interface{}{"content": []interface{}{
		map[string]interface{}{"type": "text", "text": text},
	}}, nil
}
