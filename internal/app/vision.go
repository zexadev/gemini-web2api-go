package app

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"strings"

	fhttp "github.com/bogdanfinn/fhttp"
)

// 读图 / 读视频：把客户端传来的图片或视频上传成附件，再在对话里引用。
//
// 只有登录态可用 —— 匿名能把文件传上去，但一引用就被服务端回 1100。
// 附件类型位：1=图片、2=视频、3=普通文件、4=音频，跟上传和引用共用一套（见 gemini.go 文件元组）。
// 视频实测（抓包）：上传同一条 resumable、payload 文件元组第 2 位填 2、mime video/mp4，
// 模型能读出视频内容（回「这是一个包含图标动画的短片」）。

// 单张图的大小上限。上游没给明确数字，取一个既能覆盖正常截图、又不至于让一次
// 请求拖太久的值。超了直接报错而不是硬传 —— 传上去被拒的话错误信息更难懂。
const maxImageBytes = 12 * 1024 * 1024

// 视频体积上限。视频 base64 塞进 JSON 请求体，太大会让一次请求拖很久，取一个
// 既能覆盖常见短片、又不至于把请求挂死的值。超了直接报错。
const maxVideoBytes = 50 * 1024 * 1024

// pendingUpload 是还没上传的附件。真正上传要等挑完账号和出口，
// 所以从 handler 到 streamGenerate 之间先这样带着。
type pendingUpload struct {
	Data []byte
	Name string
	Mime string
	Kind int // 1=图片，2=视频，3=普通文件，4=音频
}

// collectImages 从 OpenAI 格式的 messages 里收集附件（图片、视频、文档、音频）。
//
// 文档/音频认 file、input_file 和 Chat 的 input_audio；图片/视频认 image_url、input_image、
// video_url、input_video。
// 图片来源支持 data URL 和 http(s) 链接，后者会下载下来再传 —— 直接把链接给上游
// 是不行的，它只认自己存储里的附件。
//
// 数量和总字节上限从新往旧挑（#129）：最新一条消息里的附件必须全收，超了报错；
// 更早消息里的挑到装不下为止，再旧的丢掉、记一行日志。历史里的附件每轮都跟着重传，
// agent 用工具看的截图越积越多，一律报错的话会话撞上上限后每一轮都失败；
// 丢掉的只是最早的几张历史图。返回的附件仍按出现顺序。
func collectImages(messages []map[string]interface{}, proxyURL string) ([]pendingUpload, error) {
	all := listInputAttachments(messages)
	latest := len(messages) - 1
	var picked []pendingUpload // 从新往旧
	totalBytes, dropped := 0, 0
	for i := len(all) - 1; i >= 0; i-- {
		a := all[i]
		current := a.msg == latest
		if len(picked) >= maxAttachmentFiles {
			if !current {
				dropped = i + 1
				break
			}
			if !a.fileIDOnly() { // 只给 file_id 的照旧报它自己的错
				return nil, fmt.Errorf("at most %d attachments in the latest message", maxAttachmentFiles)
			}
		}
		file, err := loadInputAttachment(a, proxyURL, i+1)
		if err != nil {
			return nil, err
		}
		if totalBytes+len(file.Data) > maxAttachmentBytes {
			if current {
				return nil, fmt.Errorf("attachments in the latest message exceed the %d MiB total inline limit", maxAttachmentBytes>>20)
			}
			dropped = i + 1
			break
		}
		totalBytes += len(file.Data)
		picked = append(picked, file)
	}
	if dropped > 0 {
		logf("[attachments] 附件超过 %d 个或 %d MiB，丢掉历史消息里最早的 %d 个", maxAttachmentFiles, maxAttachmentBytes>>20, dropped)
	}
	for l, r := 0, len(picked)-1; l < r; l, r = l+1, r-1 {
		picked[l], picked[r] = picked[r], picked[l]
	}
	return picked, nil
}

// inputAttachment 是 messages 里的一段附件，还没解码或下载。
type inputAttachment struct {
	msg  int // 所在消息的下标
	part map[string]interface{}
	typ  string // 段的 type
	src  string // 图片/视频的来源（data URL 或 http(s)）；文档、音频和只给 file_id 的图为空
}

// fileIDOnly 是只给了 file_id、没有可取字节来源的 input_image。
func (a inputAttachment) fileIDOnly() bool { return a.typ == "input_image" && a.src == "" }

// listInputAttachments 按出现顺序列出附件段，不解码也不下载。
// 图片/视频没有来源的段跳过，只给 file_id 的 input_image 除外（留给 loadInputAttachment 报错）。
func listInputAttachments(messages []map[string]interface{}) []inputAttachment {
	var out []inputAttachment
	for i, m := range messages {
		parts, ok := m["content"].([]interface{})
		if !ok {
			continue
		}
		for _, c := range parts {
			cm, ok := c.(map[string]interface{})
			if !ok {
				continue
			}
			typ := getStr(cm, "type")
			var src string
			switch typ {
			case "input_audio", "file", "input_file":
				out = append(out, inputAttachment{msg: i, part: cm, typ: typ})
				continue
			case "image_url":
				if iu, ok := cm["image_url"].(map[string]interface{}); ok {
					src = getStr(iu, "url")
				} else {
					src = getStr(cm, "image_url")
				}
			case "input_image":
				src = firstNonEmpty(getStr(cm, "image_url"), getStr(cm, "url"), getStr(cm, "data"))
				if strings.TrimSpace(src) == "" && getStr(cm, "file_id") != "" {
					out = append(out, inputAttachment{msg: i, part: cm, typ: typ})
					continue
				}
			case "video_url":
				if vu, ok := cm["video_url"].(map[string]interface{}); ok {
					src = getStr(vu, "url")
				} else {
					src = getStr(cm, "video_url")
				}
			case "input_video":
				src = firstNonEmpty(getStr(cm, "video_url"), getStr(cm, "url"), getStr(cm, "data"))
			default:
				continue
			}
			if strings.TrimSpace(src) == "" {
				continue
			}
			out = append(out, inputAttachment{msg: i, part: cm, typ: typ, src: src})
		}
	}
	return out
}

// loadInputAttachment 把一段附件解码（http(s) 图片会下载）成待上传的字节。
// idx 从 1 数，用在报错和默认文件名里。
func loadInputAttachment(a inputAttachment, proxyURL string, idx int) (pendingUpload, error) {
	switch a.typ {
	case "input_audio":
		audio, ok := a.part["input_audio"].(map[string]interface{})
		if !ok {
			return pendingUpload{}, fmt.Errorf("audio %d: expected input_audio object", idx)
		}
		format := strings.ToLower(getStr(audio, "format"))
		mt := map[string]string{"wav": "audio/wav", "mp3": "audio/mpeg"}[format]
		if mt == "" {
			return pendingUpload{}, fmt.Errorf("audio %d: input_audio format must be wav or mp3", idx)
		}
		return materializeDocument(map[string]interface{}{"type": "input_file", "filename": fmt.Sprintf("audio%d.%s", idx, format), "mime_type": mt, "file_data": getStr(audio, "data")}, idx)
	case "file", "input_file":
		return materializeDocument(a.part, idx)
	}
	if a.fileIDOnly() {
		meta, data, err := fileStoreGet(getStr(a.part, "file_id"))
		if err != nil {
			return pendingUpload{}, fmt.Errorf("image %d: %v", idx, err)
		}
		if !strings.HasPrefix(meta.Mime, "image/") {
			return pendingUpload{}, fmt.Errorf("image %d: file_id is not an image (mime %s)", idx, meta.Mime)
		}
		name := meta.Filename
		if name == "" {
			name = fmt.Sprintf("image%d%s", idx, inlineFileName(meta.Mime))
		}
		return pendingUpload{Data: data, Name: name, Mime: meta.Mime, Kind: 1}, nil
	}
	return materializeImage(a.src, proxyURL, idx)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// materializeImage 把一个图片来源变成待上传的字节。
func materializeImage(src, proxyURL string, idx int) (pendingUpload, error) {
	if strings.HasPrefix(src, "data:") {
		return decodeDataURL(src, idx)
	}
	if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		return fetchImage(src, proxyURL, idx)
	}
	return pendingUpload{}, fmt.Errorf("image %d: unsupported source (want a data: URL or http(s) link)", idx)
}

// decodeDataURL 解析 data:<mime>;base64,<数据>。
func decodeDataURL(src string, idx int) (pendingUpload, error) {
	comma := strings.Index(src, ",")
	if comma < 0 {
		return pendingUpload{}, fmt.Errorf("image %d: malformed data URL", idx)
	}
	meta, payload := src[5:comma], src[comma+1:]
	mime := "image/png"
	if i := strings.Index(meta, ";"); i > 0 {
		mime = meta[:i]
	} else if meta != "" {
		mime = meta
	}
	var data []byte
	var err error
	if strings.Contains(meta, "base64") {
		data, err = base64.StdEncoding.DecodeString(payload)
	} else {
		data = []byte(payload)
	}
	if err != nil {
		return pendingUpload{}, fmt.Errorf("image %d: bad base64: %w", idx, err)
	}
	return newMediaUpload(data, mime, idx)
}

// fetchImage 下载远程图片。走跟正式请求同一个出口：图从别的 IP 拉、对话从这个 IP 发，
// 除了慢一点没别的好处，还多暴露一个出口。
func fetchImage(src, proxyURL string, idx int) (pendingUpload, error) {
	var body []byte
	var ctype string
	if proxyURL != "" {
		req, err := http.NewRequest("GET", src, nil)
		if err != nil {
			return pendingUpload{}, err
		}
		applyChromeHeaders(req)
		resp, err := getStdlibClient(proxyURL).Do(req)
		if err != nil {
			return pendingUpload{}, fmt.Errorf("image %d: fetch failed: %w", idx, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return pendingUpload{}, fmt.Errorf("image %d: fetch returned HTTP %d", idx, resp.StatusCode)
		}
		ctype = resp.Header.Get("Content-Type")
		body, err = io.ReadAll(io.LimitReader(resp.Body, maxImageBytes+1))
		if err != nil {
			return pendingUpload{}, err
		}
	} else {
		req, err := fhttp.NewRequest("GET", src, nil)
		if err != nil {
			return pendingUpload{}, err
		}
		applyBrowserFHeaders(req)
		resp, err := getTLSClient().Do(req)
		if err != nil {
			return pendingUpload{}, fmt.Errorf("image %d: fetch failed: %w", idx, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return pendingUpload{}, fmt.Errorf("image %d: fetch returned HTTP %d", idx, resp.StatusCode)
		}
		ctype = resp.Header.Get("Content-Type")
		body, err = io.ReadAll(io.LimitReader(resp.Body, maxImageBytes+1))
		if err != nil {
			return pendingUpload{}, err
		}
	}
	if i := strings.Index(ctype, ";"); i > 0 {
		ctype = ctype[:i]
	}
	if !strings.HasPrefix(ctype, "image/") && !strings.HasPrefix(ctype, "video/") {
		ctype = "image/png"
	}
	return newMediaUpload(body, ctype, idx)
}

// newMediaUpload 按 mime 决定这是图片还是视频：
//   - video/* → 附件类型位 2（跟抓包一致：文件元组 [路径,2,null,"video/mp4"]），上限 maxVideoBytes；
//   - 其余当图片 → 类型位 1，上限 maxImageBytes。
//
// 类型位 1/2 是服务端认媒体种类的开关，填错模型就按错的类型解析附件。
func newMediaUpload(data []byte, mime string, idx int) (pendingUpload, error) {
	if len(data) == 0 {
		return pendingUpload{}, fmt.Errorf("media %d: empty", idx)
	}
	if strings.HasPrefix(mime, "video/") {
		if len(data) > maxVideoBytes {
			return pendingUpload{}, fmt.Errorf("video %d: %d bytes exceeds the %d-byte limit",
				idx, len(data), maxVideoBytes)
		}
		return pendingUpload{
			Data: data, Mime: mime, Kind: 2,
			Name: fmt.Sprintf("video%d%s", idx, mediaExt(mime)),
		}, nil
	}
	if len(data) > maxImageBytes {
		return pendingUpload{}, fmt.Errorf("image %d: %d bytes exceeds the %d-byte limit",
			idx, len(data), maxImageBytes)
	}
	return pendingUpload{
		Data: data, Mime: mime, Kind: 1,
		Name: fmt.Sprintf("image%d%s", idx, mediaExt(mime)),
	}, nil
}

// mediaExt 按 mime 给个扩展名。文件名会显示给模型看，扩展名对不上容易让它误判。
func mediaExt(mime string) string {
	switch mime {
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "image/heic":
		return ".heic"
	case "video/mp4":
		return ".mp4"
	case "video/webm":
		return ".webm"
	case "video/quicktime":
		return ".mov"
	default:
		if strings.HasPrefix(mime, "video/") {
			return ".mp4"
		}
		return ".png"
	}
}
