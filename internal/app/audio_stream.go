package app

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	ws "golang.org/x/net/websocket"
)

// WebSocket streaming transcription (chunked PCM16 + VAD).
//
// This is deliberately NOT presented as Gemini Live: Gemini web has no public
// realtime audio protocol in this project. The gateway buffers PCM16 mono audio,
// emits utterance segments on silence/commit/max-duration, transcribes each
// segment with the normal audio upload path and sends the final text back.
//
// Protocol:
//   GET /v1/audio/transcriptions/stream?key=<api-key>&model=...&language=...&prompt=...
//   Query: sample_rate (16000), silence_ms (800), max_segment_ms (15000), vad_threshold (300)
//
//   Text messages from the client:
//     {"type":"session.update","language":"en","prompt":"...","silence_ms":800,...}
//     {"type":"audio.chunk","data":"<base64 PCM16 little-endian mono>"}
//     {"type":"audio.commit"}   flush the current segment now
//     {"type":"audio.end"}      flush + emit session.done + close
//   Binary frames are accepted as raw PCM16 chunks too.
//
//   Server events:
//     {"type":"session.created","session":{...}}
//     {"type":"transcript.segment","text":"...","start_ms":...,"end_ms":...,"final":true}
//     {"type":"session.done","text":"..."}
//     {"type":"error","error":{"message":"...","type":"..."}}

type audioStreamConfig struct {
	Model        string
	Language     string
	Prompt       string
	SampleRate   int
	SilenceMs    int
	MaxSegmentMs int
	VADThreshold int
}

func defaultAudioStreamConfig() audioStreamConfig {
	return audioStreamConfig{
		Model:        rtCfg().DefaultModel,
		SampleRate:   16000,
		SilenceMs:    800,
		MaxSegmentMs: 15000,
		VADThreshold: 300,
	}
}

func audioStreamConfigFromRequest(r *http.Request) audioStreamConfig {
	c := defaultAudioStreamConfig()
	q := r.URL.Query()
	if v := strings.TrimSpace(q.Get("model")); v != "" {
		c.Model = v
	}
	c.Language = strings.TrimSpace(q.Get("language"))
	c.Prompt = strings.TrimSpace(q.Get("prompt"))
	parseIntParam(q.Get("sample_rate"), &c.SampleRate, 8000, 48000)
	parseIntParam(q.Get("silence_ms"), &c.SilenceMs, 100, 10000)
	parseIntParam(q.Get("max_segment_ms"), &c.MaxSegmentMs, 500, 120000)
	parseIntParam(q.Get("vad_threshold"), &c.VADThreshold, 1, 32767)
	return c
}

func parseIntParam(s string, dst *int, min, max int) {
	if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
		if n < min {
			n = min
		}
		if n > max {
			n = max
		}
		*dst = n
	}
}

type pcmSegment struct {
	PCM     []byte
	StartMs int64
	EndMs   int64
}

type pcmSegmenter struct {
	sampleRate   int
	silenceMs    int
	maxSegmentMs int
	threshold    int
	inSpeech     bool
	segBuf       []byte
	carry        []byte
	totalSamples int
	segStart     int
	lastSpeech   int
}

func newPCMSegmenter(c audioStreamConfig) *pcmSegmenter {
	return &pcmSegmenter{
		sampleRate: c.SampleRate, silenceMs: c.SilenceMs, maxSegmentMs: c.MaxSegmentMs, threshold: c.VADThreshold,
	}
}

func (s *pcmSegmenter) resetSpeech() {
	s.inSpeech = false
	s.segBuf = s.segBuf[:0]
}

// Push consumes little-endian PCM16 bytes and returns completed utterance segments.
func (s *pcmSegmenter) Push(pcm []byte) []pcmSegment {
	if len(s.carry) > 0 {
		pcm = append(append([]byte(nil), s.carry...), pcm...)
		s.carry = nil
	}
	if len(pcm)%2 == 1 {
		s.carry = append([]byte(nil), pcm[len(pcm)-1])
		pcm = pcm[:len(pcm)-1]
	}
	var out []pcmSegment
	silenceSamples := s.silenceMs * s.sampleRate / 1000
	maxSamples := s.maxSegmentMs * s.sampleRate / 1000
	if silenceSamples < 1 {
		silenceSamples = 1
	}
	if maxSamples < 1 {
		maxSamples = 1
	}
	for off := 0; off+1 < len(pcm); off += 2 {
		u := int16(binary.LittleEndian.Uint16(pcm[off : off+2]))
		amp := int(u)
		if amp < 0 {
			amp = -amp
		}
		idx := s.totalSamples
		s.totalSamples++
		if amp >= s.threshold {
			if !s.inSpeech {
				s.inSpeech = true
				s.segStart = idx
				s.segBuf = s.segBuf[:0]
			}
			s.segBuf = append(s.segBuf, pcm[off], pcm[off+1])
			s.lastSpeech = idx
		} else if s.inSpeech {
			s.segBuf = append(s.segBuf, pcm[off], pcm[off+1])
		}
		if s.inSpeech && (idx-s.lastSpeech >= silenceSamples || idx-s.segStart >= maxSamples) {
			out = append(out, s.segment())
			s.resetSpeech()
		}
	}
	return out
}

func (s *pcmSegmenter) segment() pcmSegment {
	end := s.lastSpeech + 1
	startMs := int64(s.segStart) * 1000 / int64(s.sampleRate)
	endMs := int64(end) * 1000 / int64(s.sampleRate)
	return pcmSegment{PCM: append([]byte(nil), s.segBuf...), StartMs: startMs, EndMs: endMs}
}

// Flush returns the current in-progress speech segment (for audio.commit / audio.end).
func (s *pcmSegmenter) Flush() *pcmSegment {
	if !s.inSpeech || len(s.segBuf) == 0 {
		s.resetSpeech()
		return nil
	}
	seg := s.segment()
	s.resetSpeech()
	return &seg
}

func audioStreamSessionInfo(c audioStreamConfig) map[string]interface{} {
	return map[string]interface{}{
		"model": c.Model, "language": c.Language, "prompt": c.Prompt,
		"format": "pcm16", "sample_rate": c.SampleRate,
		"silence_ms": c.SilenceMs, "max_segment_ms": c.MaxSegmentMs,
		"vad_threshold": c.VADThreshold,
		"note":          "chunked transcription via Gemini web; not Gemini Live and not word-level streaming",
	}
}

func wsSendError(conn *ws.Conn, typ, msg string) {
	_ = ws.JSON.Send(conn, map[string]interface{}{
		"type": "error", "error": map[string]string{"type": typ, "message": msg},
	})
}

func handleAudioTranscriptionStream(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		handleOptions(w, r)
		return
	}
	if r.Method != http.MethodGet {
		writeAudioError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method not allowed")
		return
	}
	server := ws.Server{
		Handshake: func(*ws.Config, *http.Request) error { return nil },
		Handler:   func(conn *ws.Conn) { serveAudioStream(conn, r) },
	}
	server.ServeHTTP(w, r)
}

func serveAudioStream(conn *ws.Conn, r *http.Request) {
	defer conn.Close()
	if conn.MaxPayloadBytes < 8<<20 {
		conn.MaxPayloadBytes = 8 << 20
	}
	send := func(v interface{}) error { return ws.JSON.Send(conn, v) }

	cfg := audioStreamConfigFromRequest(r)
	seg := newPCMSegmenter(cfg)
	var allText strings.Builder
	_ = send(map[string]interface{}{"type": "session.created", "session": audioStreamSessionInfo(cfg)})

	process := func(segments []pcmSegment) {
		for _, s := range segments {
			if len(s.PCM) == 0 {
				continue
			}
			wav := pcm16WAV(s.PCM, cfg.SampleRate)
			upload := pendingUpload{Data: wav, Name: "segment.wav", Mime: "audio/wav", Kind: 4}
			text, res, err := audioTranscribeCall(cfg.Model, "transcribe", cfg.Language, cfg.Prompt, "text", upload)
			if err != nil {
				recordRequest("audio.transcriptions.stream", cfg.Model, "[audio segment]", "", res, 502, err.Error(), true)
				wsSendError(conn, "api_error", err.Error())
				continue
			}
			recordRequest("audio.transcriptions.stream", cfg.Model, "[audio segment]", text, res, 200, "", true)
			if strings.TrimSpace(text) == "" {
				continue
			}
			if allText.Len() > 0 {
				allText.WriteByte(' ')
			}
			allText.WriteString(text)
			_ = send(map[string]interface{}{
				"type": "transcript.segment", "text": text,
				"start_ms": s.StartMs, "end_ms": s.EndMs, "final": true,
			})
		}
	}

	for {
		var msg map[string]interface{}
		if err := ws.JSON.Receive(conn, &msg); err != nil {
			return
		}
		switch getStr(msg, "type") {
		case "session.update":
			if v := getStr(msg, "model"); v != "" {
				cfg.Model = v
			}
			if v := getStr(msg, "language"); v != "" {
				cfg.Language = v
			}
			if v := getStr(msg, "prompt"); v != "" {
				cfg.Prompt = v
			}
			if n, ok := msg["silence_ms"].(float64); ok && n >= 100 && n <= 10000 {
				cfg.SilenceMs = int(n)
			}
			if n, ok := msg["max_segment_ms"].(float64); ok && n >= 500 && n <= 120000 {
				cfg.MaxSegmentMs = int(n)
			}
			if n, ok := msg["vad_threshold"].(float64); ok && n >= 1 && n <= 32767 {
				cfg.VADThreshold = int(n)
			}
			if n, ok := msg["sample_rate"].(float64); ok && n >= 8000 && n <= 48000 {
				if int(n) != cfg.SampleRate {
					wsSendError(conn, "invalid_request_error", "sample_rate cannot change mid-session")
					continue
				}
			}
			seg = newPCMSegmenter(cfg)
			_ = send(map[string]interface{}{"type": "session.updated", "session": audioStreamSessionInfo(cfg)})
		case "audio.chunk":
			if v := getStr(msg, "format"); v != "" && !strings.EqualFold(v, "pcm16") {
				wsSendError(conn, "invalid_request_error", "audio.chunk format must be pcm16")
				continue
			}
			if n, ok := msg["sample_rate"].(float64); ok && int(n) != cfg.SampleRate {
				wsSendError(conn, "invalid_request_error", fmt.Sprintf("sample_rate %d does not match session %d", int(n), cfg.SampleRate))
				continue
			}
			raw, err := base64.StdEncoding.DecodeString(getStr(msg, "data"))
			if err != nil {
				wsSendError(conn, "invalid_request_error", "audio.chunk data must be base64 PCM16")
				continue
			}
			process(seg.Push(raw))
		case "audio.commit":
			if cur := seg.Flush(); cur != nil {
				process([]pcmSegment{*cur})
			}
			_ = send(map[string]interface{}{"type": "audio.committed"})
		case "audio.end":
			if cur := seg.Flush(); cur != nil {
				process([]pcmSegment{*cur})
			}
			_ = send(map[string]interface{}{"type": "session.done", "text": strings.TrimSpace(allText.String())})
			return
		case "ping":
			_ = send(map[string]interface{}{"type": "pong"})
		default:
			wsSendError(conn, "invalid_request_error", fmt.Sprintf("unknown message type %q", getStr(msg, "type")))
		}
	}
}
