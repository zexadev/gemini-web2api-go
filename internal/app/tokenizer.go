package app

import (
	"fmt"
	"os"
	"sync"
	"unicode/utf8"

	"github.com/pkoukk/tiktoken-go"
)

// tiktoken o200k_base（GPT-4o 那套 BPE）。Gemini 的分词器网页端没给，拿 Gemma 3 的
// spiece.model 当近似，同一批文本 o200k ÷ Gemma：自然中文 1.12、中英混排 1.00、英文 0.93、
// Go 代码 0.88。cl100k 对中文是 1.56，按它定上下文上限，中文只能用到真实容量的三分之二。
//
// 加载一次到内存，之后 Encode 按块数（见 countTokens）。
var (
	tokenizer     *tiktoken.Tiktoken
	tokenizerOnce sync.Once
	tokenizerOK   bool
)

func initTokenizer() {
	tokenizerOnce.Do(func() {
		// tiktoken-go 第一次加载会从远端下 o200k_base.tiktoken（约 3.6MB），
		// 缓存到 ${TIKTOKEN_CACHE_DIR}，没设就是系统临时目录下的 data-gym-cache。
		// docker 镜像里建议预先 docker build 时缓存。
		t, err := tiktoken.GetEncoding("o200k_base")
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
