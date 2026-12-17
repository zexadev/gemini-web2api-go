package app

import (
	"fmt"
	"os"
	"sync"
	"unicode/utf8"

	"github.com/pkoukk/tiktoken-go"
)

// tiktoken cl100k_base — GPT-4 BPE。Gemini 真 tokenizer Google 没公开，
// 但 BPE 层面规则相近，对中英混合都比 chars/4 准确得多（实测中文偏差 ±20% 内）。
//
// 加载一次到内存（~5MB），后续 Encode 每次 ~微秒级。
var (
	tokenizer     *tiktoken.Tiktoken
	tokenizerOnce sync.Once
	tokenizerOK   bool
)

func initTokenizer() {
	tokenizerOnce.Do(func() {
		// tiktoken-go 第一次加载会从远端下 cl100k_base.tiktoken (~3MB)，
		// 缓存到 ${TIKTOKEN_CACHE_DIR} 或 ${HOME}/.cache/tiktoken。
		// docker 镜像里建议预先 docker build 时缓存。
		t, err := tiktoken.GetEncoding("cl100k_base")
		if err != nil {
			fmt.Fprintf(os.Stderr, "[tokenizer] init failed (will fall back to chars/4): %v\n", err)
			return
		}
		tokenizer = t
		tokenizerOK = true
	})
}

// countTokens 返回文本的近似 token 数。
// tokenizer 加载失败时退回到 chars/4 估算。
func countTokens(s string) int {
	if !tokenizerOK || tokenizer == nil {
		return len(s) / 4
	}
	n := 0
	for len(s) > 0 {
		cut := countChunkEnd(s, countChunkBytes)
		n += len(tokenizer.Encode(s[:cut], nil, nil))
		s = s[cut:]
	}
	return n
}

// countChunkBytes 是分块数 token 的块长。
//
// BPE 合并对一整段没有空白的长串是平方复杂度：实测 20 万个 "a" 要 15-24 秒，40 万个 "-"
// 超过一分钟，而 usage 每个请求都要把 prompt 数一遍。按 2KB 一块数，同样的输入不到一秒。
const countChunkBytes = 2048

// countChunkEnd 返回下一块的长度：尽量断在后半块里最后一个「非空白后面的空格」前面。
// 分词规则里空格归后面那个词，断在这里跟整段数的结果一样。换行不行：标点会把后面的换行
// 吞成同一段（"{\r\n" 是一段），断在换行前会多数一个。没有这种空格才在字符边界硬切，
// 每切一刀最多多数一两个 token。
func countChunkEnd(s string, max int) int {
	if len(s) <= max {
		return len(s)
	}
	for i := max; i > max/2; i-- {
		if s[i] == ' ' && !isCountSpace(s[i-1]) {
			return i
		}
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	if cut == 0 { // 不是 UTF-8，没有字符边界可找
		cut = max
	}
	return cut
}

func isCountSpace(b byte) bool {
	return b == ' ' || b == '\n' || b == '\t' || b == '\r'
}
