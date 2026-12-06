package app

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestGenerationLegacyFeatureRequirements(t *testing.T) {
	cases := []struct {
		name                             string
		mode, tool, think                int
		paid                             bool
		autoDelete, temporary, multiTurn bool
		want                             string
	}{
		{name: "plain processSession", mode: 1},
		{name: "automatic deletion", mode: 1, autoDelete: true, want: "自动删除会话"},
		{name: "native temporary chat", mode: 1, temporary: true},
		{name: "temporary chat replaces deletion", mode: 1, autoDelete: true, temporary: true},
		{name: "Neon temporary chat needs deletion fallback", mode: 3, temporary: true, want: "自动删除会话"},
		{name: "Carbon temporary chat needs deletion fallback", mode: 8, temporary: true, want: "自动删除会话"},
		{name: "paid Hydrogen temporary chat needs deletion fallback", mode: 1, paid: true, temporary: true, want: "自动删除会话"},
		{name: "paid Auto temporary chat needs deletion fallback", mode: 6, paid: true, temporary: true, want: "自动删除会话"},
		{name: "paid Hydrogen High retains temporary chat", mode: 1, paid: true, think: thinkingExtended, temporary: true},
		{name: "paid image overrides no hang slot", mode: 1, paid: true, tool: toolImage, temporary: true},
		{name: "multi turn suppresses temporary chat", mode: 3, temporary: true, multiTurn: true},
		{name: "multi turn retains explicit deletion", mode: 3, temporary: true, multiTurn: true, autoDelete: true, want: "自动删除会话"},
		{name: "image can use direct CDN", mode: 1, tool: toolImage},
		{name: "image temporary chat overrides no hang slot", mode: 3, tool: toolImage, temporary: true},
		{name: "music requires history", mode: 1, tool: toolMusic, want: "取回音乐产物"},
		{name: "temporary music still requires history", mode: 1, tool: toolMusic, temporary: true, want: "取回音乐产物"},
		{name: "video requires history", mode: 1, tool: toolVideo, want: "取回视频产物"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withTestProxySlot(t, Proxy{}, func(c *RuntimeConfig) {
				c.AutoDeleteConversation, c.TemporaryChat, c.MultiTurn = tc.autoDelete, tc.temporary, tc.multiTurn
			})
			if got := generationLegacyFeature(ModelConfig{Mode: tc.mode, Tool: tc.tool, ThinkWire: tc.think}, tc.paid); got != tc.want {
				t.Fatalf("legacy capability=%q, want %q", got, tc.want)
			}
		})
	}
}

func TestGenerationRejectsUnavailableLegacyFeatureBeforeUpload(t *testing.T) {
	cases := []struct {
		name                  string
		mode, tool            int
		autoDelete, temporary bool
		want                  string
	}{
		{name: "automatic deletion", mode: 1, autoDelete: true, want: "自动删除会话"},
		{name: "temporary chat fallback", mode: 3, temporary: true, want: "自动删除会话"},
		{name: "music", mode: 1, tool: toolMusic, want: "取回音乐产物"},
		{name: "video", mode: 1, tool: toolVideo, want: "取回视频产物"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pageCalls, rotateCalls := 0, 0
			withGenerationPage(t, true, func(r *http.Request) (*http.Response, error) {
				switch {
				case r.URL.Host == "gemini.google.com" && r.URL.Path == "/app":
					pageCalls++
					return generationPage(200, "", `{"Lz8rbb":true}`)(r)
				case r.URL.Host == "accounts.google.com" && r.URL.Path == "/RotateCookiesPage":
					rotateCalls++
					return generationPage(503, "", "unavailable")(r)
				default:
					t.Errorf("unexpected upload or generation request: %s %s", r.Method, r.URL)
					return nil, fmt.Errorf("unexpected upstream request")
				}
			})
			rtMu.Lock()
			rtVal.AutoDeleteConversation, rtVal.TemporaryChat = tc.autoDelete, tc.temporary
			rtMu.Unlock()
			cookie := "SAPISID=legacy-feature-" + tc.name + "; OSID=test"
			id, err := accountAdd(tc.name, cookie, "")
			if err != nil {
				t.Fatal(err)
			}
			bindAccountProxy(id, 99901201)
			t.Cleanup(func() { _ = accountDelete(id); invalidateXSRF(cookie) })
			mc := ModelConfig{Mode: tc.mode, Tool: tc.tool, PinAccountID: id}
			_, err = streamGenerateOnce("hi", "hi", mc,
				[]pendingUpload{{Name: "attachment.png", Data: []byte("not uploaded")}}, nil, nil, nil)
			if !errors.Is(err, errMissingXSRFToken) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected explicit capability error, got %v", err)
			}
			if a := accountByID(id); a.FailCount != 0 || a.Status != "enabled" {
				t.Fatalf("missing capability was treated as expired login: failures=%d status=%s", a.FailCount, a.Status)
			}
			if pageCalls != 1 || rotateCalls != 1 {
				t.Fatalf("expected cached page check and one recovery attempt, got page=%d rotation=%d", pageCalls, rotateCalls)
			}
		})
	}
}

func TestLegacyFeatureRechecksAfterCookieRotation(t *testing.T) {
	for _, recoveredToken := range []bool{false, true} {
		t.Run(fmt.Sprintf("token recovered=%v", recoveredToken), func(t *testing.T) {
			pageCalls, uploadCalls := 0, 0
			uploadReached := errors.New("test reached upload after preflight")
			withGenerationPage(t, true, func(r *http.Request) (*http.Response, error) {
				switch {
				case r.URL.Host == "gemini.google.com" && r.URL.Path == "/app":
					pageCalls++
					if pageCalls == 1 {
						return generationPage(200, "", `{"Lz8rbb":false}`)(r)
					}
					body := `{"Lz8rbb":true,"qKIAYe":"test-push-id"}`
					if recoveredToken {
						body = `{"Lz8rbb":true,"SNlM0e":"recovered-token:1234567890","qKIAYe":"test-push-id"}`
					}
					return generationPage(200, "", body)(r)
				case r.URL.Host == "accounts.google.com" && r.URL.Path == "/RotateCookiesPage":
					return generationPage(200, "", `init('12345678', 658.0, 0.0, 0.0, 600.0)`)(r)
				case r.URL.Host == "accounts.google.com" && r.URL.Path == "/RotateCookies":
					resp, err := generationPage(200, "", "[]")(r)
					resp.Header.Add("Set-Cookie", "__Secure-1PSIDCC=recovered; Path=/; Secure")
					return resp, err
				case r.URL.Host == "push.clients6.google.com" && r.URL.Path == "/upload/":
					uploadCalls++
					return nil, uploadReached
				case r.URL.Host == "gemini.google.com" && r.URL.Query().Get("rpcids") == "jSf9Qc":
					return generationPage(200, "", testFrame(t, `[6,[],false]`))(r)
				default:
					t.Errorf("unexpected upstream request: %s %s", r.Method, r.URL)
					return nil, fmt.Errorf("unexpected upstream request")
				}
			})
			rtMu.Lock()
			rtVal.AutoDeleteConversation = true
			rtMu.Unlock()
			cookie := fmt.Sprintf("SAPISID=recovery-%v; OSID=test", recoveredToken)
			id, err := accountAdd("legacy-recovery", cookie, "")
			if err != nil {
				t.Fatal(err)
			}
			bindAccountProxy(id, 99901201)
			t.Cleanup(func() {
				if a := accountByID(id); a != nil {
					invalidateXSRF(a.Cookie)
				}
				_ = accountDelete(id)
				invalidateXSRF(cookie)
			})
			_, err = streamGenerateOnce("hi", "hi", ModelConfig{Mode: 1, PinAccountID: id},
				[]pendingUpload{{Name: "attachment.png", Data: []byte("test")}}, nil, nil, nil)
			wantErr := errMissingXSRFToken
			wantUploads := 0
			if recoveredToken {
				wantErr, wantUploads = uploadReached, 1
			}
			if !errors.Is(err, wantErr) || pageCalls != 2 || uploadCalls != wantUploads {
				t.Fatalf("rotation did not recheck required capability: pages=%d uploads=%d error=%v", pageCalls, uploadCalls, err)
			}
			if a := accountByID(id); a.FailCount != 0 || a.Status != "enabled" {
				t.Fatalf("recovered login was marked expired: failures=%d status=%s", a.FailCount, a.Status)
			}
		})
	}
}

func TestLegacyOperationsRejectMissingTokenBeforeHTTP(t *testing.T) {
	requests := 0
	proxy := withGenerationPage(t, true, func(r *http.Request) (*http.Response, error) {
		requests++
		return nil, fmt.Errorf("unexpected request: %s", r.URL)
	})
	const cookie = "SAPISID=legacy-operation; OSID=test"
	cases := []struct {
		name string
		call func() error
	}{
		{"delete", func() error { return deleteConversation("c_123456", cookie, "s", "", proxy, 0) }},
		{"history", func() error { _, err := pollHistoryRaw("c_123456", cookie, "s", "", proxy, 0); return err }},
		{"list", func() error { _, err := listConversations(cookie, "s", "", proxy, 5, 0); return err }},
		{"usage", func() error { _, err := fetchUsage(cookie, "s", "", proxy, 0); return err }},
		{"upscale RPC", func() error { _, err := requestUpscale("[]", "c_123456", cookie, "s", "", proxy, 0); return err }},
		{"upscale download", func() error {
			_, err := fetchUpscaledImages("", "c_123456", "r_123456", cookie, "s", "", proxy, "image/png", 0)
			return err
		}},
		{"image history fallback", func() error {
			_, err := fetchImageArtifacts("", "c_123456", cookie, "s", "", proxy, "image/png", 0)
			return err
		}},
		{"music download", func() error {
			_, _, err := fetchDownloadArtifacts("c_123456", "r_123456", cookie, "s", "", proxy, "audio/mpeg", toolMusic, 45, time.Second, 0)
			return err
		}},
		{"unexpected media", func() error {
			res := &StreamResult{Raw: testFrame(t, `[null,["c_123456","r_123456"]]`), UpstreamModel: "Lyria"}
			fetchUnrequestedMedia(ModelConfig{}, res, cookie, "s", "", proxy, 0)
			return res.MediaErr
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.call(); !errors.Is(err, errMissingXSRFToken) || xsrfErrBlamesCookie(err) {
				t.Fatalf("expected a capability error without cookie blame, got %v", err)
			}
		})
	}
	if requests != 0 {
		t.Fatalf("missing-token operations sent %d requests", requests)
	}
}

func TestImageCDNDownloadWithoutLegacyToken(t *testing.T) {
	for _, upscale := range []bool{false, true} {
		t.Run(fmt.Sprintf("upscale=%v", upscale), func(t *testing.T) {
			requests := 0
			proxy := withGenerationPage(t, true, func(r *http.Request) (*http.Response, error) {
				requests++
				if r.Method != "GET" || r.URL.Host != "lh3.googleusercontent.com" || r.URL.Path != "/gg-dl/test=s0" {
					t.Errorf("expected direct CDN fallback, got %s %s", r.Method, r.URL)
				}
				resp, err := generationPage(200, "", "image bytes")(r)
				resp.Header.Set("Content-Type", "image/png")
				return resp, err
			})
			rtMu.Lock()
			rtVal.ImageUpscale = upscale
			rtMu.Unlock()
			raw := testFrame(t, `["https://lh3.googleusercontent.com/gg-dl/test"]`)
			arts, _, err := fetchMediaArtifacts(toolImage, raw, "c_123456", "r_123456", "SAPISID=cdn", "s", "", proxy, "image/png", 0)
			if err != nil || len(arts) != 1 || string(arts[0].Data) != "image bytes" || requests != 1 {
				t.Fatalf("direct image download failed: artifacts=%v requests=%d error=%v", arts, requests, err)
			}
		})
	}
}

func TestDeleteConversationSendsTokenAndReturnsFailure(t *testing.T) {
	for _, status := range []int{200, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			calls := 0
			proxy := withGenerationPage(t, true, func(r *http.Request) (*http.Response, error) {
				calls++
				if err := r.ParseForm(); err != nil {
					t.Fatal(err)
				}
				if r.PostForm.Get("at") != "legacy-token" || r.URL.Query().Get("rpcids") != "GzXR5e" || r.URL.Path != "/u/2/_/BardChatUi/data/batchexecute" {
					t.Errorf("incorrect delete request: path=%s rpc=%s at=%q", r.URL.Path, r.URL.Query().Get("rpcids"), r.PostForm.Get("at"))
				}
				return generationPage(status, "", "response")(r)
			})
			err := deleteConversation("c_123456", "SAPISID=delete", "s", "legacy-token", proxy, 2)
			if calls != 1 || (err != nil) != (status != 200) {
				t.Fatalf("delete outcome lost: requests=%d status=%d error=%v", calls, status, err)
			}
		})
	}
}
