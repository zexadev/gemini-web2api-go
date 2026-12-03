package app

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// 内联附件的网关限制，跟 Gemini 账号额度、上下文上限无关。
// base64 在 JSON 里要先解析、再解码、再复制进上传缓冲，内存占用是附件大小的好几倍，所以总量卡 50 MiB，
// 跟单个视频上限一致。
const maxFileBytes = 50 * 1024 * 1024
const maxAttachmentBytes = 50 * 1024 * 1024

// maxRequestBodyBytes 是 /v1 和 /v1beta 请求体的读取上限：50 MiB 附件 base64 后约 67 MiB，再留文本余量。
const maxRequestBodyBytes = 80 * 1024 * 1024

// readAPIBody 按 maxRequestBodyBytes 读请求体，超限返回 413。
func readAPIBody(w http.ResponseWriter, r *http.Request) ([]byte, int, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return nil, http.StatusRequestEntityTooLarge, fmt.Errorf("request body exceeds %d MiB", maxRequestBodyBytes>>20)
		}
		return nil, http.StatusBadRequest, err
	}
	return body, 0, nil
}
const maxAttachmentFiles = 10

// Chat uses {type:file,file:{filename,file_data}}; Responses uses input_file.
// Documents, archives and audio retain their original bytes. Google decides
// whether it can analyze a format; this gateway does not extract or transcode it.
func materializeDocument(part map[string]interface{}, idx int) (pendingUpload, error) {
	file := part
	if getStr(part, "type") == "file" {
		var ok bool
		file, ok = part["file"].(map[string]interface{})
		if !ok {
			return pendingUpload{}, fmt.Errorf("file %d: expected a file object", idx)
		}
	}
	fail := func(reason string) (pendingUpload, error) {
		return pendingUpload{}, fmt.Errorf("file %d: %s", idx, reason)
	}
	if getStr(file, "file_id") != "" || getStr(file, "file_url") != "" {
		return fail("file_id and file_url are unsupported; supply filename and base64 file_data")
	}
	name := getStr(file, "filename")
	if strings.TrimSpace(name) == "" || len(name) > 255 || !utf8.ValidString(name) || strings.ContainsAny(name, "/\\") || strings.ContainsFunc(name, unicode.IsControl) {
		return fail("invalid filename")
	}
	payload := getStr(file, "file_data")
	declared := getStr(file, "mime_type")
	if strings.HasPrefix(payload, "data:") {
		comma := strings.IndexByte(payload, ',')
		if comma < 0 || !strings.HasSuffix(payload[:comma], ";base64") {
			return fail("expected a base64 data URL")
		}
		fromURL := strings.TrimSuffix(payload[5:comma], ";base64")
		if fromURL != "" {
			if declared != "" {
				a, e1 := normalizeFileMIME(declared)
				b, e2 := normalizeFileMIME(fromURL)
				if e1 != nil || e2 != nil || a != b {
					return fail("conflicting MIME types")
				}
			}
			declared = fromURL
		}
		payload = payload[comma+1:]
	}
	if len(payload) > base64.StdEncoding.EncodedLen(maxFileBytes) {
		return fail(fmt.Sprintf("exceeds the %d MiB inline file limit", maxFileBytes>>20))
	}
	data, err := base64.StdEncoding.Strict().DecodeString(payload)
	if err != nil {
		return fail("invalid base64 file_data")
	}
	if len(data) == 0 || len(data) > maxFileBytes {
		return fail(fmt.Sprintf("expected a nonempty file within the %d MiB inline file limit", maxFileBytes>>20))
	}
	mt, err := resolveFileMIME(name, declared, data)
	if err != nil {
		return fail(err.Error())
	}
	kind := 3
	if strings.HasPrefix(mt, "image/") {
		kind = 1
	} else if strings.HasPrefix(mt, "video/") {
		kind = 2
	} else if strings.HasPrefix(mt, "audio/") {
		kind = 4
	}
	return pendingUpload{Data: data, Name: name, Mime: mt, Kind: kind}, nil
}

func normalizeFileMIME(value string) (string, error) {
	mt, _, err := mime.ParseMediaType(value)
	if err != nil || !strings.Contains(mt, "/") || strings.Contains(mt, "*") {
		return "", fmt.Errorf("invalid file MIME type")
	}
	return strings.ToLower(mt), nil
}

func resolveFileMIME(name, declared string, data []byte) (string, error) {
	if declared != "" {
		mt, err := normalizeFileMIME(declared)
		if err != nil {
			return "", err
		}
		if mt != "application/octet-stream" {
			return mt, nil
		}
	}
	ext := strings.ToLower(filepath.Ext(name))
	// Keep common ambiguous extensions deterministic across host MIME databases.
	if mt := map[string]string{
		".md":       "text/markdown",
		".markdown": "text/markdown",
		".csv":      "text/csv",
		".tsv":      "text/tab-separated-values",
		".json":     "application/json",
		".jsonl":    "application/jsonl",
		".py":       "text/x-python",
		".go":       "text/x-go",
		".ts":       "text/typescript",
		".tsx":      "text/typescript",
		".js":       "text/javascript",
		".jsx":      "text/javascript",
		".yaml":     "application/yaml",
		".yml":      "application/yaml",
		".pdf":      "application/pdf",
		".zip":      "application/zip",
		".doc":      "application/msword",
		".docx":     "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		".xls":      "application/vnd.ms-excel",
		".xlsx":     "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		".ppt":      "application/vnd.ms-powerpoint",
		".pptx":     "application/vnd.openxmlformats-officedocument.presentationml.presentation",
		".wav":      "audio/wav",
		".mp3":      "audio/mpeg",
		".m4a":      "audio/mp4",
		".aac":      "audio/aac",
		".flac":     "audio/flac",
		".ogg":      "audio/ogg",
		".aiff":     "audio/aiff",
	}[ext]; mt != "" {
		return mt, nil
	}
	if mt := mime.TypeByExtension(ext); mt != "" {
		return normalizeFileMIME(mt)
	}
	return normalizeFileMIME(http.DetectContentType(data))
}

// inlineData in Gemini requests has a MIME type, but no required filename.
func inlineFileName(mt string) string {
	preferred := map[string]string{
		"text/plain":                ".txt",
		"text/markdown":             ".md",
		"text/csv":                  ".csv",
		"text/tab-separated-values": ".tsv",
		"application/json":          ".json",
		"application/pdf":           ".pdf",
		"application/zip":           ".zip",
		"audio/wav":                 ".wav",
		"audio/x-wav":               ".wav",
		"audio/mpeg":                ".mp3",
		"audio/mp4":                 ".m4a",
		"audio/aac":                 ".aac",
		"audio/flac":                ".flac",
		"audio/ogg":                 ".ogg",
		"audio/aiff":                ".aiff",
		"application/vnd.openxmlformats-officedocument.wordprocessingml.document":   ".docx",
		"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":         ".xlsx",
		"application/vnd.openxmlformats-officedocument.presentationml.presentation": ".pptx",
	}
	if ext := preferred[mt]; ext != "" {
		return "attachment" + ext
	}
	if extensions, _ := mime.ExtensionsByType(mt); len(extensions) > 0 {
		return "attachment" + extensions[0]
	}
	return "attachment.bin"
}
