package app

import (
	"encoding/json"
	"strings"
	"testing"
)

const uiSample = `Intro paragraph.

<Sequence>
  <Step subtitle="Tune first" title="Hold the Guitar">
    Sit up straight.
    * keep the thumb behind the neck
  </Step>
  <Step title="Learn Chords">
    Start with **Em** and **Am**.
  </Step>
</Sequence>

<Carousel>
  <Video component_placeholder_id="youtube_video_0" count="3" query="beginner guitar" source="youtube"/>
</Carousel>

<TemplateWidget header_title="Gear" templateName="checklist" component_placeholder_id="im_1">
` + "```json" + `
{"items":[{"id":"1","label":"Tuner","sublines":["clip-on"],"checked":false},{"id":"2","label":"Picks","checked":true}]}
` + "```" + `
</TemplateWidget>

<FollowUp label="Want a 7-day plan?" query="Give me a 7-day plan."/>

<ElicitationsGroup message="Where would you like to start?">
  <Elicitation label="Pick a guitar" query="Help me pick a guitar."/>
  <Elicitation label="Read tabs &amp; charts" query="How do I read tabs?"/>
</ElicitationsGroup>`

const uiWant = `Intro paragraph.

**1. Hold the Guitar** — Tune first

Sit up straight.
* keep the thumb behind the neck

**2. Learn Chords**

Start with **Em** and **Am**.

- [Lesson One](http://www.youtube.com/watch?v=a) — Andy
- [Lesson Two](http://www.youtube.com/watch?v=b)

**Gear**

- [ ] Tuner — clip-on
- [x] Picks

Want a 7-day plan?

Where would you like to start?
- Pick a guitar
- Read tabs & charts`

var uiSampleVideos = [][]uiVideo{{
	{Title: "Lesson One", URL: "http://www.youtube.com/watch?v=a", Channel: "Andy"},
	{Title: "Lesson Two", URL: "http://www.youtube.com/watch?v=b"},
}}

func TestRenderUIMarkup(t *testing.T) {
	if got := renderUIMarkup(uiSample, uiFrameData{videos: uiSampleVideos}, true); got != uiWant {
		t.Fatalf("渲染结果不对:\n%s", got)
	}
}

// 流式逐字喂进去，每一步的输出都必须是最终输出的前缀（deltaTracker 才能正确 diff），
// 且最后一步等于最终输出。
func TestRenderUIMarkupStreamingPrefix(t *testing.T) {
	final := renderUIMarkup(uiSample, uiFrameData{videos: uiSampleVideos}, true)
	for i := 1; i <= len(uiSample); i++ {
		got := renderUIMarkup(uiSample[:i], uiFrameData{videos: uiSampleVideos}, false)
		if !strings.HasPrefix(final, got) {
			t.Fatalf("前 %d 字节的输出不是最终输出的前缀:\n%q", i, got)
		}
		if strings.Contains(got, "<") {
			t.Fatalf("前 %d 字节的输出漏出了标签:\n%q", i, got)
		}
	}
	if got := renderUIMarkup(uiSample, uiFrameData{videos: uiSampleVideos}, false); got != final {
		t.Fatalf("完整输入的流式输出跟最终输出不一致:\n%q", got)
	}
}

// 代码围栏里的标签、未知标签、不在行首的标签都不动。
func TestRenderUIMarkupLeavesOtherTagsAlone(t *testing.T) {
	in := "Here is JSX:\n```jsx\n<Carousel>\n  <Video src=\"a.mp4\"/>\n</Carousel>\n```\n<MyWidget title=\"x\"/>\ntext <FollowUp label=\"a\"/>"
	if got := renderUIMarkup(in, uiFrameData{}, true); got != in {
		t.Fatalf("不该改动:\n%s", got)
	}
}

// 结构残缺的块（上游中途重启生成会把半截标签和新回答混在一起）原样保留，不吞掉中间的正文。
func TestRenderUIMarkupMalformedKept(t *testing.T) {
	in := "<Carousel>\n  <Video component_placeholder_id=\"youtube_video_0\" query=\"half\nNew answer starts here.\n</Carousel>"
	if got := renderUIMarkup(in, uiFrameData{}, true); got != in {
		t.Fatalf("残缺块应原样保留:\n%s", got)
	}
	unclosed := "a\n<Sequence>\n  <Step title=\"x\">\n    body"
	if got := renderUIMarkup(unclosed, uiFrameData{}, true); got != unclosed {
		t.Fatalf("没闭合的块应原样保留:\n%s", got)
	}
	if got := renderUIMarkup(unclosed, uiFrameData{}, false); got != "a" {
		t.Fatalf("流式下没闭合的块应扣住:\n%q", got)
	}
}

// 视频对不上数据时整块丢掉，不留空行堆。
func TestRenderUIMarkupCarouselWithoutVideos(t *testing.T) {
	in := "before\n\n<Carousel>\n  <Video component_placeholder_id=\"youtube_video_0\"/>\n</Carousel>\n\nafter"
	if got := renderUIMarkup(in, uiFrameData{}, true); got != "before\n\nafter" {
		t.Fatalf("got %q", got)
	}
}

func TestVideosInLine(t *testing.T) {
	video := []interface{}{"Title A", "id", "http://www.youtube.com/watch?v=a", "Chan", nil}
	cand := make([]interface{}, 13)
	cand[0] = "rc_1"
	cand[1] = []interface{}{"text"}
	cand[12] = []interface{}{nil, nil, nil, nil, []interface{}{
		[]interface{}{nil, nil, nil, nil, []interface{}{[]interface{}{video}}},
	}}
	inner := make([]interface{}, 5)
	inner[4] = []interface{}{cand}
	innerJSON, _ := json.Marshal(inner)
	line, _ := json.Marshal([]interface{}{[]interface{}{"wrb.fr", nil, string(innerJSON)}})
	got := videosInLine(string(line))
	if len(got) != 1 || len(got[0]) != 1 || got[0][0] != (uiVideo{"Title A", "http://www.youtube.com/watch?v=a", "Chan"}) {
		t.Fatalf("got %+v", got)
	}
}

// 生图占位链在任何位置都去掉；流式逐字喂时不吐出半条链，且每步都是最终输出的前缀。
func TestStripImagePlaceholders(t *testing.T) {
	in := "Here you go:\n\nhttp://googleusercontent.com/image_generation_content/0_480\n\nand another http://googleusercontent.com/image_generation_content/1 done\nhttp://googleusercontent.com/image_generation_content/2_7"
	want := "Here you go:\n\n\nand another done\n"
	final := stripImagePlaceholders(in, true)
	if final != want {
		t.Fatalf("got %q", final)
	}
	for i := 1; i <= len(in); i++ {
		got := stripImagePlaceholders(in[:i], false)
		if !strings.HasPrefix(final, got) {
			t.Fatalf("前 %d 字节的输出不是最终输出的前缀: %q", i, got)
		}
		if strings.Contains(got, "googleusercontent") || strings.HasSuffix(got, "http") {
			t.Fatalf("前 %d 字节漏出半条占位链: %q", i, got)
		}
	}
	// 普通链接不动
	plain := "see http://example.com/x"
	if got := stripImagePlaceholders(plain, true); got != plain {
		t.Fatalf("got %q", got)
	}
}

func TestRenderUIMarkupSteps(t *testing.T) {
	in := "Intro.\n\n<Steps>\n  <Step subtitle=\"1 min\" title=\"Open the panel\">\n    Click **Extensions**.\n  </Step>\n  <Step title=\"Install\">\n    Press install.\n  </Step>\n</Steps>"
	seq := strings.ReplaceAll(strings.ReplaceAll(in, "<Steps>", "<Sequence>"), "</Steps>", "</Sequence>")
	got, want := renderUIMarkup(in, uiFrameData{}, true), renderUIMarkup(seq, uiFrameData{}, true)
	if got != want || strings.Contains(got, "<Step") {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

// #139：<Timeline>/<TimelineEvent> 时间线。样本取自提报人贴的真实回复（节选）。
func TestRenderUIMarkupTimeline(t *testing.T) {
	in := "Note that the school week runs **Sunday to Thursday**.\n\n<Timeline>\n" +
		"<TimelineEvent title=\"Term 2 starts (Winter Term)\" time=\"4 January 2027\">\n" +
		"Students return after the winter break.\nRamadan runs from 8 February to 4 March.\n" +
		"</TimelineEvent>\n" +
		"<TimelineEvent title=\"Spring Term Break\" time=\"7 – 16 March 2027\">\n" +
		"Ten-day break between Term 2 and Term 3.\n" +
		"</TimelineEvent>\n" +
		"<TimelineEvent title=\"Last day &amp; prizegiving\"/>\n" +
		"</Timeline>\n\nAfter."
	want := "Note that the school week runs **Sunday to Thursday**.\n\n" +
		"- **Term 2 starts (Winter Term)**\n  *4 January 2027*\n\n" +
		"  Students return after the winter break.\n  Ramadan runs from 8 February to 4 March.\n\n" +
		"- **Spring Term Break**\n  *7 – 16 March 2027*\n\n" +
		"  Ten-day break between Term 2 and Term 3.\n\n" +
		"- **Last day & prizegiving**\n\nAfter."
	if got := renderUIMarkup(in, uiFrameData{}, true); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}

	// 流式：每一步都是最终输出的前缀，不漏标签
	final := renderUIMarkup(in, uiFrameData{}, true)
	for i := 1; i <= len(in); i++ {
		got := renderUIMarkup(in[:i], uiFrameData{}, false)
		if !strings.HasPrefix(final, got) || strings.Contains(got, "<Timeline") {
			t.Fatalf("前 %d 字节: %q", i, got)
		}
	}

	// 结构不对（事件之外夹了正文）原样保留
	bad := "<Timeline>\n<TimelineEvent title=\"a\" time=\"b\">\nx\n</TimelineEvent>\nstray text\n</Timeline>"
	if got := renderUIMarkup(bad, uiFrameData{}, true); got != bad {
		t.Fatalf("残缺块应原样保留: %q", got)
	}
}
