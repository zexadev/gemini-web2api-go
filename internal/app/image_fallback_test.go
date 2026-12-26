package app

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type fallbackCall struct {
	prompt, latest string
	mc             ModelConfig
	streaming      bool
	images         int
}

// stubImageFallback 设好 image_fallback_models 和档位，把发请求换成 gen，返回调用记录。
func stubImageFallback(t *testing.T, models string, paid bool,
	gen func(mc ModelConfig, onDelta func(string)) (*StreamResult, error)) *[]fallbackCall {
	t.Helper()
	oldRT, oldGen, oldPaid := rtCfg(), generateWithFiles, imageFallbackPaid
	t.Cleanup(func() {
		rtMu.Lock()
		rtVal = oldRT
		rtMu.Unlock()
		generateWithFiles, imageFallbackPaid = oldGen, oldPaid
	})
	rtMu.Lock()
	rtVal.ImageFallbackModels = models
	rtMu.Unlock()
	imageFallbackPaid = func(int64, int64) bool { return paid }
	calls := &[]fallbackCall{}
	generateWithFiles = func(prompt, latest string, mc ModelConfig, pending []pendingUpload,
		onDelta, onReasoning func(string)) (*StreamResult, error) {
		*calls = append(*calls, fallbackCall{prompt, latest, mc, onDelta != nil || onReasoning != nil, len(pending)})
		return gen(mc, onDelta)
	}
	return calls
}

// 出错的那次：带着号和出口的归属，错误是包过一层的出错话术（流式路径就是这样）。
func failedImage() (*StreamResult, error) {
	return &StreamResult{AccountID: 7, ProxyID: 3}, fmt.Errorf("read body: %w", errUpstreamFailureReply)
}

func TestImageFallbackAfterFailureReply(t *testing.T) {
	png := []byte("PNGDATA")
	calls := stubImageFallback(t, "gemini-4-carbon, gemini-4-neon", true,
		func(mc ModelConfig, _ func(string)) (*StreamResult, error) {
			switch mc.HexID {
			case Models["gemini-image"].HexID:
				return failedImage()
			case hexArgon4: // Carbon 回了文字没出图：接着换
				return &StreamResult{UpstreamModel: "4 Carbon"}, nil
			default:
				return &StreamResult{UpstreamModel: "Nano Banana 2.1",
					Artifacts: []MediaArtifact{{Mime: "image/png", Data: png}}}, nil
			}
		})
	text, tcs, res, err := callGemini("a cat", "a cat", Models["gemini-image"], nil,
		[]pendingUpload{{Data: []byte("x"), Kind: 1}}, func(string) {}, func(string) {})
	if err != nil {
		t.Fatalf("fallback should succeed: %v", err)
	}
	if want := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png); !strings.Contains(text, want) {
		t.Fatalf("image not in reply: %q", text)
	}
	if tcs != nil || res.UpstreamModel != "Nano Banana 2.1" {
		t.Fatalf("result should come from the fallback request: %+v", res)
	}
	if len(*calls) != 3 {
		t.Fatalf("want gemini-image + carbon + neon, got %d calls", len(*calls))
	}
	if !(*calls)[0].streaming {
		t.Fatal("the original request must keep the client's callbacks")
	}
	for i, want := range []string{hexArgon4, hexNeon4} {
		c := (*calls)[i+1]
		if c.mc.HexID != want || c.mc.Tool != 0 {
			t.Errorf("call %d: model %+v, want text model %s", i+1, c.mc, want)
		}
		if c.mc.PinAccountID != 7 {
			t.Errorf("call %d: must stay on the account that failed, got %d", i+1, c.mc.PinAccountID)
		}
		if c.mc.Upstream != "" {
			t.Errorf("call %d: strict_model would flag Nano Banana as a downgrade", i+1)
		}
		if c.prompt != "Generate an image: a cat" || c.latest != "Generate an image: a cat" {
			t.Errorf("call %d: prompt %q / %q", i+1, c.prompt, c.latest)
		}
		if c.streaming {
			t.Errorf("call %d: nothing may reach the client before an image is in hand", i+1)
		}
		if c.images != 1 {
			t.Errorf("call %d: input images dropped", i+1)
		}
	}
}

func TestImageFallbackNotTriggered(t *testing.T) {
	failure := func(mc ModelConfig, _ func(string)) (*StreamResult, error) { return failedImage() }
	for _, tc := range []struct {
		name   string
		models string
		paid   bool
		model  string
		gen    func(ModelConfig, func(string)) (*StreamResult, error)
	}{
		{"off", "", true, "gemini-image", failure},
		{"free account", "gemini-4-carbon", false, "gemini-image", failure},
		{"gif", "gemini-4-carbon", true, "gemini-gif", failure},
		{"not a failure reply", "gemini-4-carbon", true, "gemini-image",
			func(ModelConfig, func(string)) (*StreamResult, error) {
				return &StreamResult{AccountID: 7}, errors.New("upstream returned no content frame (raw 288 bytes)")
			}},
		{"anonymous", "gemini-4-carbon", true, "gemini-image",
			func(ModelConfig, func(string)) (*StreamResult, error) {
				return &StreamResult{}, errUpstreamFailureReply
			}},
		{"already streamed", "gemini-4-carbon", true, "gemini-image",
			func(mc ModelConfig, onDelta func(string)) (*StreamResult, error) {
				if onDelta != nil {
					onDelta("partial")
				}
				return failedImage()
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := stubImageFallback(t, tc.models, tc.paid, tc.gen)
			_, _, _, err := callGemini("a cat", "a cat", Models[tc.model], nil, nil, func(string) {}, nil)
			if err == nil {
				t.Fatal("want the original error")
			}
			if len(*calls) != 1 {
				t.Fatalf("no fallback expected, got %d calls", len(*calls))
			}
			if strings.Contains(err.Error(), "image fallback") {
				t.Fatalf("want the original error untouched: %v", err)
			}
		})
	}
}

func TestImageFallbackAllFail(t *testing.T) {
	calls := stubImageFallback(t, "gemini-4-carbon,gemini-4-neon", true,
		func(mc ModelConfig, _ func(string)) (*StreamResult, error) {
			switch mc.HexID {
			case Models["gemini-image"].HexID:
				return failedImage()
			case hexArgon4:
				return &StreamResult{}, errUpstreamFailureReply
			default: // 取回的不是图也不算
				return &StreamResult{UpstreamModel: "Lyria 3",
					Artifacts: []MediaArtifact{{Mime: "audio/mpeg", Data: []byte("x")}}}, nil
			}
		})
	text, _, res, err := callGemini("a cat", "a cat", Models["gemini-image"], nil, nil, nil, nil)
	if err == nil || text != "" {
		t.Fatalf("want an error when no fallback produced an image, got %q", text)
	}
	if !errors.Is(err, errUpstreamFailureReply) {
		t.Fatalf("the original cause must stay matchable: %v", err)
	}
	for _, want := range []string{"gemini-4-carbon", "gemini-4-neon", "Lyria 3"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should mention %q: %v", want, err)
		}
	}
	if res == nil || res.AccountID != 7 {
		t.Fatalf("failure should keep the original attribution: %+v", res)
	}
	if (*calls)[0].streaming {
		t.Fatal("a non-streaming request must stay non-streaming")
	}
}

func TestImageFallbackModelsConfig(t *testing.T) {
	for _, tc := range []struct {
		v  string
		ok bool
	}{
		{"", true},
		{"gemini-4-carbon, gemini-4-neon", true},
		{"gemini-image", false},
		{"gemini-4-carbon,nope", false},
	} {
		if err := validateImageFallbackModels(tc.v); (err == nil) != tc.ok {
			t.Errorf("%q: err=%v, want ok=%v", tc.v, err, tc.ok)
		}
	}

	saved := cfg
	t.Cleanup(func() { cfg = saved; initRuntimeConfig() })
	cfg = defaultConfig()
	cfg.DBPath = saved.DBPath
	initRuntimeConfig()
	c := rtCfg()
	c.ImageFallbackModels = "gemini-music"
	if err := validateRuntimeConfig(c); err == nil {
		t.Error("panel save must reject a media model")
	}
}

// 存过的配置里有个后来下线的模型名：去掉它，其余面板配置照常生效。
func TestImageFallbackModelsPrunedOnLoad(t *testing.T) {
	Models["tmp-retired"] = ModelConfig{HexID: hexFlash36, Mode: 1, Retired: "gone"}
	saved, oldKV := cfg, kvGet(runtimeConfigKey)
	t.Cleanup(func() {
		delete(Models, "tmp-retired")
		_ = kvSet(runtimeConfigKey, oldKV)
		cfg = saved
		initRuntimeConfig()
	})
	// config.json 里的同理：不去掉的话面板原样点保存会被校验拒掉。
	cfg = defaultConfig()
	cfg.DBPath = saved.DBPath
	cfg.ImageFallbackModels = "tmp-retired,gemini-4-carbon"
	if err := kvSet(runtimeConfigKey, ""); err != nil {
		t.Fatal(err)
	}
	initRuntimeConfig()
	if got := rtCfg().ImageFallbackModels; got != "gemini-4-carbon" {
		t.Fatalf("config.json value not pruned: %q", got)
	}

	cfg.ImageFallbackModels = ""
	initRuntimeConfig()
	c := rtCfg()
	c.RetryAttempts = 7
	c.ImageFallbackModels = "gemini-4-carbon,tmp-retired, gemini-4-neon"
	b, _ := json.Marshal(c)
	if err := kvSet(runtimeConfigKey, string(b)); err != nil {
		t.Fatal(err)
	}
	initRuntimeConfig()
	got := rtCfg()
	if got.RetryAttempts != 7 {
		t.Fatal("saved panel config was dropped")
	}
	if got.ImageFallbackModels != "gemini-4-carbon,gemini-4-neon" {
		t.Fatalf("retired name not pruned: %q", got.ImageFallbackModels)
	}
}

func TestImageFallbackPromptNoDuplicatePrefix(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"a cat in the rain", "Generate an image: a cat in the rain"},
		{"Generate an image: a cat", "Generate an image: a cat"},
		{"generate an image of a minimalist blue cube", "generate an image of a minimalist blue cube"},
		{"Create an image of a fox", "Create an image of a fox"},
		{"Draw a lighthouse at dusk", "Draw a lighthouse at dusk"},
		{"  Generate an image: spaced", "Generate an image: spaced"},
	}
	for _, tc := range cases {
		if got := imageFallbackPrompt(tc.in); got != tc.want {
			t.Errorf("imageFallbackPrompt(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
