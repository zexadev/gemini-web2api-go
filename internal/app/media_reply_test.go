package app

import (
	"strings"
	"testing"
)

// #107：生图请求被上游拒绝（没出图）时返回拒绝原文；出了图却取不回才报错。
func TestMediaReplyImage(t *testing.T) {
	img := ModelConfig{Tool: toolImage}
	started := `[["wrb.fr",null,"[null,[\"c_1\",\"r_1\"],null,null,[[\"rc_1\",[\"http://googleusercontent.com/image_generation_content/0_1\"]]]]"]]`
	refused := `[["wrb.fr",null,"[null,[\"c_1\",\"r_1\"],null,null,[[\"rc_1\",[\"I can't generate an image of a naked woman.\"]]]]"]]`

	// 上游拒绝：没有占位链、有正文 → 原样返回正文，不报错
	got, err := mediaReply(img, "I can't generate an image of a naked woman.", &StreamResult{Raw: refused})
	if err != nil || got != "I can't generate an image of a naked woman." {
		t.Fatalf("拒绝应返回原文: got %q err %v", got, err)
	}

	// 出了图但没取回 → 仍报错
	if _, err := mediaReply(img, "", &StreamResult{Raw: started}); err == nil {
		t.Fatal("出图但没取回应报错")
	}
	// 出了图、带开场白但没取回 → 仍报错，开场白不算成功
	if _, err := mediaReply(img, "Here is your image.", &StreamResult{Raw: started}); err == nil {
		t.Fatal("出图但没取回、只有开场白时应报错")
	}

	// 没出图也没正文 → 报错
	if _, err := mediaReply(img, "", &StreamResult{Raw: refused}); err == nil {
		t.Fatal("没图没正文应报错")
	}

	// 正常出图 → 正文后附 data URL
	got, err = mediaReply(img, "", &StreamResult{Raw: started, Artifacts: []MediaArtifact{{Mime: "image/png", Data: []byte{1, 2, 3}}}})
	if err != nil || !strings.Contains(got, "data:image/png;base64,") {
		t.Fatalf("正常出图应附 data URL: got %q err %v", got, err)
	}
}

// 音乐、视频的产物在会话历史里，不按占位链判，没取回一律报错（行为不变）。
func TestMediaReplyMusicNoArtifactStillErrors(t *testing.T) {
	for _, tool := range []int{toolMusic, toolVideo} {
		if _, err := mediaReply(ModelConfig{Tool: tool}, "some text", &StreamResult{Raw: "x"}); err == nil {
			t.Fatalf("tool=%d 没取回产物应报错", tool)
		}
	}
}

func TestImageGenStarted(t *testing.T) {
	if !imageGenStarted(`..."http://googleusercontent.com/image_generation_content/0_107"...`) {
		t.Fatal("带占位链应判为已出图")
	}
	if imageGenStarted(`..."I cannot generate an image of a person being decapitated."...`) {
		t.Fatal("拒绝文本不应判为已出图")
	}
}
