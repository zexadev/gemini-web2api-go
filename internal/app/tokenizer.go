package app

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"strconv"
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

// o200kGz 是 o200k_base.tiktoken 的 gzip（gzip -9 -n），原文件取自
// https://openaipublic.blob.core.windows.net/encodings/o200k_base.tiktoken，
// 解压后 SHA-256 446a9538cb6c348e3516120d7c08b09f57c36495e2acfffe59a5bf8b0cfb1a2d（跟 openai/tiktoken
// 里的 expected_hash 一致，测试会核对）。存 gzip 不存原文：原文 3.6MB 是文本，Windows 上 autocrlf
// 检出会变成 \r\n，排名解析就挂了。
//
//go:embed o200k_base.tiktoken.gz
var o200kGz []byte

const o200kURL = "https://openaipublic.blob.core.windows.net/encodings/o200k_base.tiktoken"

// embeddedBpeLoader 从 o200kGz 读词表。tiktoken-go 默认的加载器启动时联网下载、缓存在临时目录，
// 下不到 token 数就退回字节数估算，上限判断跟着偏（#148 起上限按 token 算）。别的编码照旧交给默认加载器。
type embeddedBpeLoader struct{}

func (embeddedBpeLoader) LoadTiktokenBpe(file string) (map[string]int, error) {
	if file != o200kURL {
		return tiktoken.NewDefaultBpeLoader().LoadTiktokenBpe(file)
	}
	zr, err := gzip.NewReader(bytes.NewReader(o200kGz))
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		return nil, err
	}
	ranks := make(map[string]int, 200000)
	for _, line := range bytes.Split(raw, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		tok, rank, ok := bytes.Cut(line, []byte{' '})
		if !ok {
			return nil, fmt.Errorf("o200k_base: bad line %q", line)
		}
		b, err := base64.StdEncoding.DecodeString(string(tok))
		if err != nil {
			return nil, err
		}
		n, err := strconv.Atoi(string(rank))
		if err != nil {
			return nil, err
		}
		ranks[string(b)] = n
	}
	return ranks, nil
}

func initTokenizer() {
	tokenizerOnce.Do(func() {
		tiktoken.SetBpeLoader(embeddedBpeLoader{})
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
