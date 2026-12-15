package app

import (
	"strings"
	"unicode/utf8"
)

// 上游改写已发正文时，找一个「从哪接着发」的对齐点（#135 #137）。
//
// 已发出的内容收不回来，所以客户端最终看到的是 sent[:cp] + sent[cp:] + full[resume:]。
// 只要 sent[cp:]（旧版本那一小段）对应的就是 full[cp:resume]（新版本同一段），客户端拿到的
// 跟最终正文只差改写的那几个字，后面一字不丢。旧做法是对不上就整段放弃，#135 因此丢了
// 2862 字节里的 1227 字节，且请求日志仍是 200、客户端无从察觉。

const (
	// 改写段不超过这么多字符时，逐字对齐（编辑距离）；更长的用尾部锚点找。
	resyncAlignMaxRunes = 512
	// 尾部锚点的字节数。
	resyncAnchorBytes = 64
)

// resyncOffset 返回 full 里接着发的位置 resume（rune 边界），以及公共前缀长度 cp 和
// 对齐代价 cost（逐字对齐时是编辑距离；走锚点时是 -1，锚点也没找到时是 -2）。
// 调用方保证 sent 不是 full 的前缀。
func resyncOffset(sent, full string) (resume, cp, cost int) {
	cp = commonPrefixLen(sent, full)
	for cp > 0 && ((cp < len(full) && !utf8.RuneStart(full[cp])) || (cp < len(sent) && !utf8.RuneStart(sent[cp]))) {
		cp--
	}
	oldSeg, rest := sent[cp:], full[cp:]
	if rest == "" {
		return len(full), cp, 0
	}

	if old := []rune(oldSeg); len(old) <= resyncAlignMaxRunes {
		j, d := alignPrefix(old, rest)
		return cp + j, cp, d
	}

	// 改写段很长（比如中途已经续发过、或者闸门那份实际发出文本跟最终正文差得多）：
	// 拿已发内容的最后一截当锚点，在 rest 里找结尾最接近原长度的那一处。
	a := len(sent) - resyncAnchorBytes
	for a < len(sent) && !utf8.RuneStart(sent[a]) {
		a++
	}
	anchor := sent[a:]
	want := len(oldSeg)
	best, bestDiff := -1, 0
	for from := 0; ; {
		i := strings.Index(rest[from:], anchor)
		if i < 0 {
			break
		}
		end := from + i + len(anchor)
		if diff := absInt(end - want); best < 0 || diff < bestDiff {
			best, bestDiff = end, diff
		}
		from += i + 1
	}
	if best >= 0 {
		return cp + best, cp, -1
	}
	j := min(want, len(rest))
	for j < len(rest) && !utf8.RuneStart(rest[j]) {
		j++
	}
	return cp + j, cp, -2
}

// alignPrefix 在 rest 的前缀里找跟 old 编辑距离最小的那一段，返回它的字节长度和距离。
// 距离相同时取最长的（多出来的那几个字跟旧版对得上，不该再发一遍）。只看 rest 开头 2×len(old)+64 个字符，够覆盖改写。
func alignPrefix(old []rune, rest string) (int, int) {
	win := make([]rune, 0, 2*len(old)+64)
	offs := []int{0} // offs[j] = win[:j] 的字节长度
	for i, r := range rest {
		if len(win) == cap(win) {
			break
		}
		win = append(win, r)
		offs = append(offs, i+utf8.RuneLen(r))
	}
	// prev[j] = old[:i] 与 win[:j] 的编辑距离
	prev := make([]int, len(win)+1)
	cur := make([]int, len(win)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(old); i++ {
		cur[0] = i
		for j := 1; j <= len(win); j++ {
			c := prev[j-1]
			if old[i-1] != win[j-1] {
				c++
			}
			cur[j] = min(c, prev[j]+1, cur[j-1]+1)
		}
		prev, cur = cur, prev
	}
	bestJ := 0
	for j := 1; j <= len(win); j++ {
		if prev[j] <= prev[bestJ] {
			bestJ = j
		}
	}
	return offs[bestJ], prev[bestJ]
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
