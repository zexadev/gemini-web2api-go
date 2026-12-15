package app

import (
	"encoding/json"
	"html"
	"regexp"
	"strconv"
	"strings"
)

// 网页端的「生成式 UI」组件标记。
//
// 2026-11 起上游在正文里直接写组件标签，网页前端把它们渲染成卡片：
//
//	<Sequence><Step title=… subtitle=…>正文</Step>…</Sequence>          步骤卡片
//	<Steps><Step …>…</Step>…</Steps>                                     步骤卡片（同上，另一个名字）
//	<Carousel><Video component_placeholder_id="youtube_video_N" …/></Carousel>  视频轮播
//	<ElicitationsGroup message=…><Elicitation label=… query=…/>…</ElicitationsGroup>  追问建议
//	<FollowUp label=… query=…/>                                         单条追问
//	<TemplateWidget header_title=… templateName="checklist">```json …```</TemplateWidget>  清单
//	<TemplateWidget hide_header="true" templateName="component_library">```json 组件树```</TemplateWidget>  排行图等（#130）
//	<Timeline><TimelineEvent title=… time=…>正文</TimelineEvent>…</Timeline>  时间线（#139）
//	<Image alt=… caption=… src="image_agent_tag_N"/>                    搜来的网页图片（#130）
//	<Image alt=… src="image_generation_content/N"/>                      生图的占位（#123）
//
// 匿名和登录态都会出，模型头下标 8 的旗标怎么填都关不掉，只能在这边转成 Markdown，
// 否则客户端看到的是一堆裸标签。视频的标题/链接不在标签里，在同一帧的
// inner[4][0][12][4][N][4][0]（N 对应占位 id 的后缀），闭合标签出现的那一帧里就有。网页图片的
// 数据在 inner[4][0][12][1]，第一帧就有、比标签先到。
//
// 只认行首的已知标签、跳过代码围栏里的内容：用户让模型写 HTML/JSX 时别误伤。

// uiFrameData 是同一帧里正文之外的组件数据，渲染组件时按占位 id 取。
type uiFrameData struct {
	videos [][]uiVideo        // 视频轮播，下标对应 youtube_video_N 的 N
	images map[string]uiImage // 网页图片，key 是 image_agent_tag_N
}

// uiImage 是一张网页图片：缩略图、来源页、站名或版权署名。
type uiImage struct {
	Thumb, Page, Credit string
}

// uiVideo 是视频轮播里的一条。
type uiVideo struct {
	Title, URL, Channel string
}

var uiBlockTags = map[string]bool{
	"Sequence": true, "Steps": true, "Carousel": true, "ElicitationsGroup": true,
	"FollowUp": true, "TemplateWidget": true, "Timeline": true, "Image": true,
}

var (
	uiOpenRe  = regexp.MustCompile(`^<([A-Z][A-Za-z]*)(?:[\s/>]|$)`)
	uiAttrRe  = regexp.MustCompile(`([A-Za-z_][\w-]*)="([^"]*)"`)
	uiVideoRe = regexp.MustCompile(`^youtube_video_(\d+)$`)
)

// videosInLine 从一帧里取视频轮播数据，下标对应 youtube_video_N 的 N。
func videosInLine(line string) [][]uiVideo {
	inner := innerOfLine(line)
	cand := jsonIndex(jsonIndex(inner, 4), 0)
	groups, _ := jsonIndex(jsonIndex(cand, 12), 4).([]interface{})
	var out [][]uiVideo
	for _, g := range groups {
		var vs []uiVideo
		items, _ := jsonIndex(jsonIndex(g, 4), 0).([]interface{})
		for _, it := range items {
			title, _ := jsonIndex(it, 0).(string)
			url, _ := jsonIndex(it, 2).(string)
			channel, _ := jsonIndex(it, 3).(string)
			if title != "" && url != "" {
				vs = append(vs, uiVideo{Title: title, URL: url, Channel: channel})
			}
		}
		out = append(out, vs)
	}
	return out
}

// imagesInLine 从一帧里取网页图片数据，key 是占位 id（image_agent_tag_N）。
//
// 每条 inner[4][0][12][1][i] 是一张候选图（实测）：[0][0][0] 原图、[1][0][0] 来源页、
// [1][5] 站名、[3][0][0] gstatic 缩略图、[7][0] 占位链 http://googleusercontent.com/<id>。
// 候选可能比正文用到的多（一次 8 张只用 2 张），只能按 id 认领，不能按顺序。
// Getty 这类授权图没有站名，署名在 [0][10]，原图和缩略图是同一个 gstatic 链接。
//
// 只取缩略图不取原图：缩略图在 Google 的公开域名上、不要 cookie，客户端能直接加载；
// 原图在任意第三方站点，经来源页也能找到。
func imagesInLine(line string) map[string]uiImage {
	cand := jsonIndex(jsonIndex(innerOfLine(line), 4), 0)
	items, _ := jsonIndex(jsonIndex(cand, 12), 1).([]interface{})
	out := map[string]uiImage{}
	for _, it := range items {
		key, _ := jsonIndex(jsonIndex(it, 7), 0).(string)
		key = strings.TrimPrefix(key, googleUserContentPrefix)
		thumb, _ := jsonIndex(jsonIndex(jsonIndex(it, 3), 0), 0).(string)
		if !strings.HasPrefix(key, imageAgentTagPrefix) || !strings.HasPrefix(thumb, "https://") {
			continue
		}
		page, _ := jsonIndex(jsonIndex(jsonIndex(it, 1), 0), 0).(string)
		credit, _ := jsonIndex(jsonIndex(it, 1), 5).(string)
		if credit == "" {
			credit, _ = jsonIndex(jsonIndex(it, 0), 10).(string)
		}
		if !strings.HasPrefix(page, "https://") && !strings.HasPrefix(page, "http://") {
			page = ""
		}
		out[key] = uiImage{Thumb: thumb, Page: page, Credit: credit}
	}
	return out
}

const (
	googleUserContentPrefix = "http://googleusercontent.com/"
	imageAgentTagPrefix     = "image_agent_tag_"
	imageGenSrcPrefix       = "image_generation_content/"
)

// imageTagSrc 取 <Image> 标签的 src，去掉可能带的 http://googleusercontent.com/ 前缀。
func imageTagSrc(attrs map[string]string) string {
	return strings.TrimPrefix(attrs["src"], googleUserContentPrefix)
}

// innerOfLine 解出 wrb.fr 帧里的 inner 数组，不是内容帧返回 nil。
func innerOfLine(line string) []interface{} {
	if !strings.Contains(line, `"wrb.fr"`) {
		return nil
	}
	var arr []interface{}
	if json.Unmarshal([]byte(line), &arr) != nil || len(arr) == 0 {
		return nil
	}
	s, _ := jsonIndex(arr[0], 2).(string)
	var inner []interface{}
	if s == "" || json.Unmarshal([]byte(s), &inner) != nil {
		return nil
	}
	return inner
}

func jsonIndex(v interface{}, i int) interface{} {
	a, ok := v.([]interface{})
	if !ok || i < 0 || i >= len(a) {
		return nil
	}
	return a[i]
}

// renderUIMarkup 把正文里的组件标签转成 Markdown。
//
// final=false 用于流式：没闭合的组件、以及末尾一行可能是组件开头的半截，都从那里截断不输出，
// 等后续帧补全再渲染。这样每次的输出都是最终输出的前缀，deltaTracker 的前缀 diff 照常成立。
func renderUIMarkup(text string, data uiFrameData, final bool) string {
	if !strings.Contains(text, "<") {
		return text
	}
	lines := strings.Split(text, "\n")
	var out []string
	inFence := false
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			out = append(out, line)
			continue
		}
		if inFence {
			out = append(out, line)
			continue
		}
		last := i == len(lines)-1
		if !final && last && uiMaybeOpening(trimmed) {
			break // 末尾半行，可能是组件开头，等下一帧
		}
		m := uiOpenRe.FindStringSubmatch(trimmed)
		if m == nil || !uiBlockTags[m[1]] {
			out = append(out, line)
			continue
		}
		name := m[1]
		end := -1
		if strings.HasSuffix(trimmed, "/>") {
			end = i
		} else {
			for j := i + 1; j < len(lines); j++ {
				if strings.TrimSpace(lines[j]) == "</"+name+">" {
					end = j
					break
				}
			}
		}
		if end < 0 {
			if final {
				out = append(out, line) // 没闭合就原样留下
				continue
			}
			break
		}
		body := lines[i+1 : max(end, i+1)]
		if !uiBlockWellFormed(name, trimmed, body) {
			// 结构不对（上游中途重启生成时会把半截标签和新回答混在一起）：原样留下，不吞内容
			out = append(out, lines[i:end+1]...)
			i = end
			continue
		}
		rendered := renderUIBlock(name, uiAttrs(trimmed), body, data)
		if rendered == "" {
			// 整块丢弃时顺带吞掉后面一个空行，免得留下连续空行
			if end+1 < len(lines) && strings.TrimSpace(lines[end+1]) == "" && len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
				end++
			}
		} else {
			out = append(out, rendered)
		}
		i = end
	}
	return strings.Join(out, "\n")
}

// uiMaybeOpening 判断一行（可能是半截）会不会是已知组件的开头。
func uiMaybeOpening(trimmed string) bool {
	if !strings.HasPrefix(trimmed, "<") {
		return false
	}
	name := trimmed[1:]
	if k := strings.IndexAny(name, " \t/>"); k >= 0 {
		return uiBlockTags[name[:k]]
	}
	// "<" "<Seq" 这类名字还没写完的
	for tag := range uiBlockTags {
		if strings.HasPrefix(tag, name) {
			return true
		}
	}
	return false
}

func uiAttrs(tagLine string) map[string]string {
	attrs := map[string]string{}
	for _, m := range uiAttrRe.FindAllStringSubmatch(tagLine, -1) {
		attrs[m[1]] = html.UnescapeString(m[2])
	}
	return attrs
}

// uiBlockWellFormed 校验组件结构：开标签写在一行里；轮播和追问组每行都是完整的子标签；
// 步骤组在 <Step>…</Step> 之外只能是空行。不合格的块不渲染。
func uiBlockWellFormed(name, open string, body []string) bool {
	if !strings.HasSuffix(open, ">") {
		return false
	}
	child := map[string]string{"Carousel": "<Video", "ElicitationsGroup": "<Elicitation"}[name]
	switch name {
	case "Carousel", "ElicitationsGroup":
		for _, l := range body {
			t := strings.TrimSpace(l)
			if t != "" && !(strings.HasPrefix(t, child) && strings.HasSuffix(t, "/>")) {
				return false
			}
		}
	case "Sequence", "Steps":
		return uiChildrenWellFormed(body, "Step")
	case "Timeline":
		return uiChildrenWellFormed(body, "TimelineEvent")
	case "Image":
		// 只认自闭合、src 是已知两种占位的；别的 src 不知道是什么，原样留下
		src := imageTagSrc(uiAttrs(open))
		return strings.HasSuffix(open, "/>") &&
			(strings.HasPrefix(src, imageAgentTagPrefix) || strings.HasPrefix(src, imageGenSrcPrefix))
	}
	return true
}

// uiChildrenWellFormed 校验容器体：<child …/> 或 <child …>…</child> 之外只能是空行。
func uiChildrenWellFormed(body []string, child string) bool {
	open, closeTag := "<"+child, "</"+child+">"
	inChild := false
	for _, l := range body {
		t := strings.TrimSpace(l)
		switch {
		case inChild && t == closeTag:
			inChild = false
		case inChild:
		case strings.HasPrefix(t, open) && strings.HasSuffix(t, "/>"):
		case strings.HasPrefix(t, open) && strings.HasSuffix(t, ">"):
			inChild = true
		case t != "":
			return false
		}
	}
	return !inChild
}

// uiChild 是容器里的一个子组件：开标签上的属性 + 标签之间的正文行。
type uiChild struct {
	attrs   map[string]string
	content []string
}

// uiChildItems 按顺序取出容器体里的 <child> 子组件，跳过别的行。
func uiChildItems(body []string, child string) []uiChild {
	open, closeTag := "<"+child, "</"+child+">"
	var items []uiChild
	for i := 0; i < len(body); i++ {
		t := strings.TrimSpace(body[i])
		if !strings.HasPrefix(t, open) {
			continue
		}
		it := uiChild{attrs: uiAttrs(t)}
		if !strings.HasSuffix(t, "/>") {
			for i++; i < len(body) && strings.TrimSpace(body[i]) != closeTag; i++ {
				it.content = append(it.content, body[i])
			}
		}
		items = append(items, it)
	}
	return items
}

func renderUIBlock(name string, attrs map[string]string, body []string, data uiFrameData) string {
	switch name {
	case "Sequence", "Steps":
		return renderUISequence(body)
	case "Carousel":
		return renderUICarousel(body, data.videos)
	case "ElicitationsGroup":
		var b strings.Builder
		b.WriteString(attrs["message"])
		for _, l := range body {
			a := uiAttrs(l)
			if a["label"] != "" {
				b.WriteString("\n- " + a["label"])
			}
		}
		return strings.TrimSpace(b.String())
	case "FollowUp":
		return attrs["label"]
	case "TemplateWidget":
		return renderUITemplate(attrs, body)
	case "Timeline":
		return renderUITimeline(body)
	case "Image":
		return renderUIImage(attrs, data.images)
	}
	return ""
}

// renderUIImage：网页图片换成「缩略图，点开是来源页」，下面一行斜体写说明和站名；
// 帧里找不到这张图的数据就只留说明。生图的占位标签整行去掉：真图我们另外取回附在末尾。
func renderUIImage(attrs map[string]string, images map[string]uiImage) string {
	src := imageTagSrc(attrs)
	if !strings.HasPrefix(src, imageAgentTagPrefix) {
		return ""
	}
	caption := attrs["caption"]
	img, ok := images[src]
	var parts []string
	if ok {
		alt := attrs["alt"]
		if alt == "" {
			alt = caption
		}
		md := "![" + mdEscape(alt) + "](" + mdURL(img.Thumb) + ")"
		if img.Page != "" {
			md = "[" + md + "](" + mdURL(img.Page) + ")"
		}
		parts = append(parts, md)
	}
	desc := caption
	if ok && img.Credit != "" {
		if desc != "" {
			desc += " — "
		}
		desc += img.Credit
	}
	if desc == "" && !ok {
		desc = attrs["alt"]
	}
	if desc != "" {
		parts = append(parts, "*"+mdEscape(desc)+"*")
	}
	return strings.Join(parts, "\n\n")
}

// mdEscape 转义会打断链接文字和斜体的字符。
func mdEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`, `*`, `\*`).Replace(s)
}

// mdURL 让网址能放进 Markdown 的 (…)：括号和空白会提前结束链接。
func mdURL(u string) string {
	return strings.NewReplacer("(", "%28", ")", "%29", " ", "%20", "\n", "", "\r", "").Replace(u)
}

// renderUITimeline 把 <TimelineEvent> 渲染成列表项：粗体标题，时间单独一行用斜体（时间线里
// 日期是主信息，不像步骤的 subtitle 那样接在标题后面），正文缩进放在下面。
func renderUITimeline(body []string) string {
	var parts []string
	for _, it := range uiChildItems(body, "TimelineEvent") {
		item := "- **" + it.attrs["title"] + "**"
		if tm := it.attrs["time"]; tm != "" {
			item += "\n  *" + tm + "*"
		}
		if c := strings.TrimSpace(dedent(it.content)); c != "" {
			// 正文缩进两格，留在列表项里；空行不加缩进
			lines := strings.Split(c, "\n")
			for i, l := range lines {
				if strings.TrimSpace(l) != "" {
					lines[i] = "  " + l
				}
			}
			item += "\n\n" + strings.Join(lines, "\n")
		}
		parts = append(parts, item)
	}
	return strings.Join(parts, "\n\n")
}

// renderUISequence 把 <Step> 渲染成带序号的粗体小标题 + 正文。
func renderUISequence(body []string) string {
	var parts []string
	for i, it := range uiChildItems(body, "Step") {
		a := it.attrs
		head := "**" + strconv.Itoa(i+1) + ". " + a["title"] + "**"
		if a["subtitle"] != "" {
			head += " — " + a["subtitle"]
		}
		if c := strings.TrimSpace(dedent(it.content)); c != "" {
			head += "\n\n" + c
		}
		parts = append(parts, head)
	}
	return strings.Join(parts, "\n\n")
}

// renderUICarousel 把视频占位换成链接列表；数据对不上就整块丢掉，不留空标签。
func renderUICarousel(body []string, videos [][]uiVideo) string {
	var items []string
	for _, l := range body {
		m := uiVideoRe.FindStringSubmatch(uiAttrs(l)["component_placeholder_id"])
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		if n >= len(videos) {
			continue
		}
		for _, v := range videos[n] {
			item := "- [" + v.Title + "](" + v.URL + ")"
			if v.Channel != "" {
				item += " — " + v.Channel
			}
			items = append(items, item)
		}
	}
	return strings.Join(items, "\n")
}

// renderUITemplate：清单模板的 JSON 转成任务列表，别的模板保留标题和原内容。
func renderUITemplate(attrs map[string]string, body []string) string {
	head := ""
	if attrs["header_title"] != "" {
		head = "**" + attrs["header_title"] + "**\n\n"
	}
	raw := strings.TrimSpace(dedent(body))
	if attrs["templateName"] == "checklist" {
		js := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(raw, "```json"), "```"), "```")
		var data struct {
			Items []struct {
				Label    string   `json:"label"`
				Sublines []string `json:"sublines"`
				Checked  bool     `json:"checked"`
			} `json:"items"`
		}
		if json.Unmarshal([]byte(js), &data) == nil && len(data.Items) > 0 {
			var b strings.Builder
			for _, it := range data.Items {
				box := "[ ]"
				if it.Checked {
					box = "[x]"
				}
				b.WriteString("- " + box + " " + it.Label)
				if len(it.Sublines) > 0 {
					b.WriteString(" — " + strings.Join(it.Sublines, "; "))
				}
				b.WriteString("\n")
			}
			return head + strings.TrimRight(b.String(), "\n")
		}
	}
	if attrs["templateName"] == "component_library" {
		js := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(raw, "```json"), "```"), "```")
		if md, ok := renderUIComponents(js); ok {
			if attrs["hide_header"] == "true" {
				head = "" // 网页上不显示它，组件树自己的 heading 就是标题
			}
			return head + md
		}
	}
	return strings.TrimSpace(head + raw)
}

// uiComponent 是 component_library 组件树里的一个节点，字段取自实测。
type uiComponent struct {
	Type       string        `json:"type"`
	Title      string        `json:"title"`
	Subtitle   string        `json:"subtitle"`
	Text       string        `json:"text"`
	Tone       string        `json:"tone"`
	Label      string        `json:"label"`
	Value      *float64      `json:"value"`
	ValueLabel string        `json:"value_label"`
	Children   []uiComponent `json:"children"`
}

var uiNumberedLabelRe = regexp.MustCompile(`^\d+\.\s`)

// renderUIComponents 把 component_library 模板（网页上画成排行条形图等，#130）转成 Markdown。
//
// 2026-12-15 实测两次都是 {"v":1,"recipe":"ranking_bars","children":[heading, stack[progress…], text]}：
// heading 转粗体标题 + 斜体副标题，progress 转列表项「标签 — 数值」，text 转段落（muted 用斜体），
// stack 按顺序展开。只要出现别的节点类型就返回 false，整块按原样输出（标题 + 原 JSON），不丢内容。
func renderUIComponents(js string) (string, bool) {
	var root uiComponent
	if json.Unmarshal([]byte(js), &root) != nil || len(root.Children) == 0 {
		return "", false
	}
	var blocks []string
	if !renderUIComponentNodes(root.Children, &blocks) || len(blocks) == 0 {
		return "", false
	}
	return strings.Join(blocks, "\n\n"), true
}

func renderUIComponentNodes(nodes []uiComponent, blocks *[]string) bool {
	var items []string // 连续的 progress 收成一个列表
	flush := func() {
		if len(items) > 0 {
			*blocks = append(*blocks, strings.Join(items, "\n"))
			items = nil
		}
	}
	for _, n := range nodes {
		switch n.Type {
		case "heading":
			flush()
			if n.Title != "" {
				*blocks = append(*blocks, "**"+mdEscape(n.Title)+"**")
			}
			if n.Subtitle != "" {
				*blocks = append(*blocks, "*"+mdEscape(n.Subtitle)+"*")
			}
		case "progress":
			v := n.ValueLabel
			if v == "" && n.Value != nil {
				v = strconv.FormatFloat(*n.Value, 'f', -1, 64)
			}
			item := n.Label
			if v != "" {
				item += " — " + v
			}
			// 标签自带「1. 」序号的直接当有序列表，再套「- 」会变成嵌套列表
			if !uiNumberedLabelRe.MatchString(item) {
				item = "- " + item
			}
			items = append(items, item)
		case "text":
			flush()
			if n.Text == "" {
				continue
			}
			if n.Tone == "muted" {
				*blocks = append(*blocks, "*"+mdEscape(n.Text)+"*")
			} else {
				*blocks = append(*blocks, n.Text)
			}
		case "stack":
			flush()
			if !renderUIComponentNodes(n.Children, blocks) {
				return false
			}
		default:
			return false
		}
	}
	flush()
	return true
}

// dedent 去掉各行共同的前导空白。
func dedent(lines []string) string {
	common := -1
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		n := len(l) - len(strings.TrimLeft(l, " \t"))
		if common < 0 || n < common {
			common = n
		}
	}
	if common <= 0 {
		return strings.Join(lines, "\n")
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		if len(l) >= common {
			out[i] = l[common:]
		} else {
			out[i] = strings.TrimLeft(l, " \t")
		}
	}
	return strings.Join(out, "\n")
}

// renderedTextsInLine 是 textsInLine 加组件渲染、去生图占位链。视频、网页图片的数据只在正文里有
// 对应标签时才去解析。
func renderedTextsInLine(line string, final bool) []string {
	ts := textsInLine(line)
	var data uiFrameData
	for i, t := range ts {
		if data.videos == nil && strings.Contains(t, "<Carousel") {
			data.videos = videosInLine(line)
		}
		if data.images == nil && strings.Contains(t, "<Image") {
			data.images = imagesInLine(line)
		}
		ts[i] = stripImagePlaceholders(renderUIMarkup(t, data, final), final)
	}
	return ts
}

// 正文里的两种占位链，都是网页前端放卡片的位置，网页外打不开，对客户端只是噪音：
//   - image_generation_content/0_N：生图回复里放图片的位置。真图我们另行下载附在末尾。
//   - action_card_content/N：动作卡片（「在 YouTube Music 播放」、表格回答末尾那条，#130），
//     单独一行写在正文里，卡片内容在响应的别处。
const actionCardPlaceholderPrefix = "http://googleusercontent.com/action_card_content/"

var (
	placeholderPrefixes = []string{imageGenPlaceholderPrefix, actionCardPlaceholderPrefix}
	imagePlaceholderRe  = regexp.MustCompile(`(?:` + regexp.QuoteMeta(imageGenPlaceholderPrefix) + `|` +
		regexp.QuoteMeta(actionCardPlaceholderPrefix) + `)\d+(?:_\d+)?[ \t]*\n?`)
)

// stripImagePlaceholders 去掉正文里的占位链（生图、动作卡片），位置不限。
// final=false 时末尾若是占位链的半截前缀先扣住，免得流式把半条链吐出去。
func stripImagePlaceholders(text string, final bool) string {
	if !final {
		// 占位链一直延伸到末尾时还可能在长（0_ → 0_480），整段扣住
		for _, p := range placeholderPrefixes {
			if i := strings.LastIndex(text, p); i >= 0 && strings.Trim(text[i+len(p):], "0123456789_") == "" {
				text = text[:i]
			}
		}
	}
	if strings.Contains(text, googleUserContentPrefix) {
		text = imagePlaceholderRe.ReplaceAllString(text, "")
	}
	if !final {
		if tail := text[strings.LastIndexAny(text, " \t\n")+1:]; tail != "" {
			for _, p := range placeholderPrefixes {
				if strings.HasPrefix(p, tail) {
					text = text[:len(text)-len(tail)]
					break
				}
			}
		}
	}
	return text
}
