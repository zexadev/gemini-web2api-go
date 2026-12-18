package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Local OpenAI-compatible /v1/files store. Bytes and metadata live beside the
// SQLite DB (or in ./data/files for other databases), so file_id references can
// be resolved later by chat/responses/messages/image requests.
//
// Files are stored as <id>.bin + <id>.json with mode 0600 inside a 0700 dir.

type storedFile struct {
	ID        string `json:"id"`
	Object    string `json:"object"`
	Bytes     int64  `json:"bytes"`
	CreatedAt int64  `json:"created_at"`
	Filename  string `json:"filename"`
	Purpose   string `json:"purpose"`
	Mime      string `json:"mime_type,omitempty"`
	Status    string `json:"status"`
}

func fileStoreDir() string {
	db := cfg.DBPath
	if strings.TrimSpace(db) == "" {
		db = filepath.Join("data", "gemini.db")
	}
	return filepath.Join(filepath.Dir(db), "files")
}

func validStoredFileID(id string) bool {
	if len(id) != len("file-")+24 || !strings.HasPrefix(id, "file-") {
		return false
	}
	for _, r := range id[len("file-"):] {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func fileStoreSave(filename, purpose, mimeType string, data []byte) (storedFile, error) {
	if len(data) == 0 || len(data) > maxFileBytes {
		return storedFile{}, fmt.Errorf("expected a nonempty file within the %d MiB limit", maxFileBytes>>20)
	}
	id := "file-" + randHex(24)
	meta := storedFile{
		ID: id, Object: "file", Bytes: int64(len(data)), CreatedAt: time.Now().Unix(),
		Filename: filename, Purpose: purpose, Mime: mimeType, Status: "processed",
	}
	dir := fileStoreDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return storedFile{}, err
	}
	binPath := filepath.Join(dir, id+".bin")
	metaPath := filepath.Join(dir, id+".json")
	if err := writeFileAtomic(binPath, data, 0o600); err != nil {
		return storedFile{}, err
	}
	b, err := json.Marshal(meta)
	if err != nil {
		_ = os.Remove(binPath)
		return storedFile{}, err
	}
	if err := writeFileAtomic(metaPath, b, 0o600); err != nil {
		_ = os.Remove(binPath)
		return storedFile{}, err
	}
	return meta, nil
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

func fileStoreGetMeta(id string) (storedFile, error) {
	if !validStoredFileID(id) {
		return storedFile{}, fmt.Errorf("unknown file_id %q", id)
	}
	path := filepath.Join(fileStoreDir(), id+".json")
	b, err := os.ReadFile(path)
	if err != nil {
		return storedFile{}, fmt.Errorf("unknown file_id %q", id)
	}
	var meta storedFile
	if err := json.Unmarshal(b, &meta); err != nil {
		return storedFile{}, err
	}
	if ttl := fileStoreTTL(); ttl > 0 && meta.CreatedAt <= time.Now().Add(-ttl).Unix() {
		_ = os.Remove(filepath.Join(fileStoreDir(), id+".bin"))
		_ = os.Remove(path)
		return storedFile{}, fmt.Errorf("unknown file_id %q", id)
	}
	return meta, nil
}

func fileStoreGet(id string) (storedFile, []byte, error) {
	meta, err := fileStoreGetMeta(id)
	if err != nil {
		return storedFile{}, nil, err
	}
	data, err := os.ReadFile(filepath.Join(fileStoreDir(), id+".bin"))
	if err != nil {
		return storedFile{}, nil, err
	}
	return meta, data, nil
}

func fileStoreDelete(id string) error {
	if !validStoredFileID(id) {
		return fmt.Errorf("unknown file_id %q", id)
	}
	if _, err := os.Stat(filepath.Join(fileStoreDir(), id+".json")); err != nil {
		return fmt.Errorf("unknown file_id %q", id)
	}
	_ = os.Remove(filepath.Join(fileStoreDir(), id+".bin"))
	if err := os.Remove(filepath.Join(fileStoreDir(), id+".json")); err != nil {
		return err
	}
	return nil
}

func fileStoreTTL() time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(os.Getenv("FILES_TTL_HOURS")))
	if err != nil || n <= 0 {
		return 0
	}
	return time.Duration(n) * time.Hour
}

// fileStorePruneExpired removes files older than FILES_TTL_HOURS when configured.
func fileStorePruneExpired() {
	ttl := fileStoreTTL()
	if ttl <= 0 {
		return
	}
	cutoff := time.Now().Add(-ttl).Unix()
	entries, err := os.ReadDir(fileStoreDir())
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(fileStoreDir(), e.Name())
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var meta storedFile
		if json.Unmarshal(b, &meta) != nil || meta.ID == "" {
			continue
		}
		if meta.CreatedAt <= cutoff {
			_ = os.Remove(filepath.Join(fileStoreDir(), meta.ID+".bin"))
			_ = os.Remove(path)
		}
	}
}

func fileStoreList() ([]storedFile, error) {
	fileStorePruneExpired()
	entries, err := os.ReadDir(fileStoreDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []storedFile
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(fileStoreDir(), e.Name()))
		if err != nil {
			continue
		}
		var meta storedFile
		if json.Unmarshal(b, &meta) == nil && meta.ID != "" {
			out = append(out, meta)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out, nil
}

func writeFilesError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]interface{}{"error": map[string]string{
		"message": msg, "type": "invalid_request_error",
	}})
}

func handleFilesAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		handleOptions(w, r)
		return
	}
	fileStorePruneExpired()
	switch r.Method {
	case http.MethodGet:
		files, err := fileStoreList()
		if err != nil {
			writeFilesError(w, http.StatusInternalServerError, err.Error())
			return
		}
		data := make([]interface{}, 0, len(files))
		for _, f := range files {
			data = append(data, f)
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"object": "list", "data": data})
	case http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
		if err := r.ParseMultipartForm(16 << 20); err != nil {
			writeFilesError(w, http.StatusBadRequest, "invalid multipart form: "+err.Error())
			return
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		f, hdr, err := r.FormFile("file")
		if err != nil {
			writeFilesError(w, http.StatusBadRequest, "file field is required")
			return
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
		if err != nil {
			writeFilesError(w, http.StatusBadRequest, err.Error())
			return
		}
		if len(data) == 0 || len(data) > maxFileBytes {
			writeFilesError(w, http.StatusBadRequest, fmt.Sprintf("file must be 1..%d bytes", maxFileBytes))
			return
		}
		filename := strings.TrimSpace(hdr.Filename)
		if filename == "" {
			filename = "upload.bin"
		}
		purpose := strings.TrimSpace(r.FormValue("purpose"))
		if purpose == "" {
			purpose = "user_data"
		}
		mt := strings.TrimSpace(hdr.Header.Get("Content-Type"))
		mt, _ = resolveFileMIME(filename, mt, data)
		meta, err := fileStoreSave(filename, purpose, mt, data)
		if err != nil {
			writeFilesError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, meta)
	default:
		writeFilesError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func handleFileItem(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		handleOptions(w, r)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/v1/files/")
	content := false
	if strings.HasSuffix(rest, "/content") {
		content = true
		rest = strings.TrimSuffix(rest, "/content")
	}
	id := strings.TrimSpace(rest)
	if !validStoredFileID(id) {
		writeFilesError(w, http.StatusNotFound, "file not found")
		return
	}
	if content {
		if r.Method != http.MethodGet {
			writeFilesError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		meta, data, err := fileStoreGet(id)
		if err != nil {
			writeFilesError(w, http.StatusNotFound, err.Error())
			return
		}
		if meta.Mime != "" {
			w.Header().Set("Content-Type", meta.Mime)
		}
		w.Header().Set("Content-Disposition", `attachment; filename="`+strings.ReplaceAll(meta.Filename, `"`, "")+`"`)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
		return
	}
	switch r.Method {
	case http.MethodGet:
		meta, err := fileStoreGetMeta(id)
		if err != nil {
			writeFilesError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, meta)
	case http.MethodDelete:
		if err := fileStoreDelete(id); err != nil {
			writeFilesError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"id": id, "object": "file", "deleted": true})
	default:
		writeFilesError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
