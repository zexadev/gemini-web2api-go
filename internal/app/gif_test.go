package app

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// 生图请求被上游转成异步动图时，生成响应只有受理帧（「正在生成GIF…」+ video_generation），
// 没有正文。必须当成已受理，不能当空响应重试：重试一次就多排一个动图。
func TestGIFAckIsAccepted(t *testing.T) {
	raw, err := os.ReadFile("testdata/gif_ack_raw.txt")
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if hasContentFrame(s) {
		t.Fatal("fixture should have no text content frame")
	}
	if !gifAccepted(toolImage, s) {
		t.Fatal("GIF ack on an image request must be treated as accepted")
	}
	if videoAccepted(toolImage, s) || gifAccepted(0, s) {
		t.Fatal("only image requests take the GIF path")
	}
	// 正常出静态图的响应带 image_generation_content 占位链，不算动图任务。
	still := s + "\n[[\"wrb.fr\",null,\"[\\\"http://googleusercontent.com/image_generation_content/0\\\"]\"]]"
	if gifJobQueued(still) {
		t.Fatal("a still-image response is not a GIF job")
	}
}

// hNvQHb 历史体：turns 里每一轮是 [[cid, rid], null, [prompt], [[[rcid, [reply]], …]]]。
func gifHistory(t *testing.T, turns ...[]interface{}) string {
	t.Helper()
	payload, _ := json.Marshal([]interface{}{turns})
	line, _ := json.Marshal([]interface{}{[]interface{}{"wrb.fr", "hNvQHb", string(payload)}})
	return ")]}'\n\n" + string(line) + "\n"
}

func gifTurn(rid, reply string, extra ...interface{}) []interface{} {
	cand := []interface{}{"rc_" + rid, []interface{}{reply}}
	cand = append(cand, extra...)
	return []interface{}{[]interface{}{"c_gif", rid}, nil, []interface{}{"prompt"},
		[]interface{}{[]interface{}{cand}}}
}

func withGIFStubs(t *testing.T, bodies []string, files map[string][]byte) *[]string {
	t.Helper()
	oldPoll, oldDL, oldInt := pollHistoryFn, downloadBytesFn, gifPollInterval
	t.Cleanup(func() { pollHistoryFn, downloadBytesFn, gifPollInterval = oldPoll, oldDL, oldInt })
	gifPollInterval = 0
	calls := 0
	pollHistoryFn = func(string, string, string, string, string, int) (string, error) {
		b := bodies[min(calls, len(bodies)-1)]
		calls++
		return b, nil
	}
	var fetched []string
	downloadBytesFn = func(u, _, _, _ string, _ int) (string, []byte, error) {
		fetched = append(fetched, u)
		for prefix, data := range files {
			if strings.HasPrefix(u, prefix) {
				return "image/gif", data, nil
			}
		}
		t.Errorf("unexpected download %s", u)
		return "", nil, os.ErrNotExist
	}
	return &fetched
}

// 轮询到这一轮出现 generated_animated_image 才下载，只下这一轮的 lh3 链，只收 GIF 字节；
// 别的轮次的动图、contribution 的 .pb 链都不碰。
func TestFetchGIFArtifacts(t *testing.T) {
	gif := append([]byte("GIF89a"), 1, 2, 3)
	const mine = "https://lh3.googleusercontent.com/gg/MINE"
	const other = "https://lh3.googleusercontent.com/gg/OTHER"
	const preview = "https://lh3.googleusercontent.com/gg/PREVIEW"
	const pb = "https://contribution.usercontent.google.com/download?c=THOUGHT"
	ready := gifTurn("r_mine", "你的 GIF 已准备就绪！\n\nhttp://googleusercontent.com/generated_animated_image/1",
		[]interface{}{mine, preview, pb})
	generating := gifTurn("r_mine", "正在生成GIF，这可能需要几分钟时间", "video_generation")
	otherTurn := gifTurn("r_other", "http://googleusercontent.com/generated_animated_image/2", other)
	fetched := withGIFStubs(t,
		[]string{gifHistory(t, otherTurn, generating), gifHistory(t, otherTurn, ready)},
		map[string][]byte{mine: gif, preview: []byte("RIFF....WEBP"), other: gif})

	arts, err := fetchGIFArtifacts("c_gif", "r_mine", "", "", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(arts) != 1 || arts[0].Mime != "image/gif" || string(arts[0].Data) != string(gif) {
		t.Fatalf("artifacts = %+v", arts)
	}
	for _, u := range *fetched {
		if strings.HasPrefix(u, other) || strings.HasPrefix(u, pb) {
			t.Fatalf("downloaded %s, which is not this turn's GIF", u)
		}
	}
}

// 这一轮回了文字、没有 video_generation：上游没排动图任务，直接报错，不干等 3 分钟。
func TestFetchGIFArtifactsRefusal(t *testing.T) {
	withGIFStubs(t, []string{gifHistory(t, gifTurn("r_mine", "I can't make that GIF."))}, nil)
	_, err := fetchGIFArtifacts("c_gif", "r_mine", "", "", "", "", 0)
	if err == nil || !strings.Contains(err.Error(), "I can't make that GIF.") {
		t.Fatalf("err = %v", err)
	}
}

// gemini-gif：生图工具 + 选项 64，要登录，提示词前写明要 GIF（只发选项不提 GIF，上游出静态图）。
func TestGIFModel(t *testing.T) {
	mc, ok := Models["gemini-gif"]
	if !ok || mc.Tool != toolImage || mc.ToolOption != toolOptionGIF {
		t.Fatalf("gemini-gif = %+v", mc)
	}
	if !modelNeedsLogin(mc) {
		t.Fatal("gemini-gif needs a signed-in cookie")
	}
	p := gifPrompt("一只柴犬在雪地里打滚")
	if !strings.Contains(p, "animated GIF") || !strings.HasSuffix(p, "一只柴犬在雪地里打滚") {
		t.Fatalf("gifPrompt = %q", p)
	}
}

// 临时对话生效时 gemini-image 被转成动图，取不回（会话历史是空壳），要立刻报错；
// 没发临时对话、或出的是静态图，都照常去取。
func TestGIFBlockedByTempChat(t *testing.T) {
	raw, err := os.ReadFile("testdata/gif_ack_raw.txt")
	if err != nil {
		t.Fatal(err)
	}
	if gifBlockedByTempChat(toolImage, true, string(raw)) != errGIFTempChat {
		t.Fatal("GIF job under a temporary chat must fail fast")
	}
	if gifBlockedByTempChat(toolImage, false, string(raw)) != nil {
		t.Fatal("without a temporary chat the GIF can be fetched")
	}
	still := "[[\"wrb.fr\",null,\"[\\\"http://googleusercontent.com/image_generation_content/0\\\"]\"]]"
	if gifBlockedByTempChat(toolImage, true, still) != nil {
		t.Fatal("a still image under a temporary chat is fetched from the response as before")
	}
}
