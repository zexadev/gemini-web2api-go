package app

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// 编进去的词表就是 OpenAI 发布的那份：解压后的 SHA-256 跟 openai/tiktoken 的 expected_hash 一致，
// 每行一个 token。
func TestEmbeddedO200kIsOfficial(t *testing.T) {
	zr, err := gzip.NewReader(bytes.NewReader(o200kGz))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != "446a9538cb6c348e3516120d7c08b09f57c36495e2acfffe59a5bf8b0cfb1a2d" {
		t.Fatalf("o200k_base 词表 SHA-256 不对：%s", got)
	}
	ranks, err := embeddedBpeLoader{}.LoadTiktokenBpe(o200kURL)
	if err != nil {
		t.Fatal(err)
	}
	if len(ranks) != 199998 {
		t.Fatalf("词表应有 199998 项，读出 %d", len(ranks))
	}
}

// 没有缓存、连不上网，分词器也要加载上：上限按 token 算，退回字节估算就不准了。
// 在子进程里跑，tiktoken-go 的编码缓存和 http 代理设置都是新的；代理指向一个关着的端口，
// 加载器要是去联网就失败。
func TestTokenizerLoadsOffline(t *testing.T) {
	if os.Getenv("GW2A_TOKENIZER_CHILD") == "1" {
		initTokenizer()
		if !tokenizerOK {
			t.Fatal("没有网络时分词器没加载上")
		}
		if n := countTokens("hello world"); n != 2 {
			t.Fatalf(`"hello world" 应是 2 个 token，数出 %d`, n)
		}
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestTokenizerLoadsOffline$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(),
		"GW2A_TOKENIZER_CHILD=1",
		"TIKTOKEN_CACHE_DIR="+t.TempDir(),
		"HTTPS_PROXY=http://127.0.0.1:1", "https_proxy=http://127.0.0.1:1",
		"HTTP_PROXY=http://127.0.0.1:1", "http_proxy=http://127.0.0.1:1",
		"NO_PROXY=", "no_proxy=",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("子进程失败：%v\n%s", err, out)
	}
	if !strings.Contains(string(out), "--- PASS: TestTokenizerLoadsOffline") {
		t.Fatalf("子进程没跑到这个测试：\n%s", out)
	}
}

// 分块数出来的数跟整段数的要基本一致：正常文本误差在千分之五以内。
func TestCountTokensChunkedMatchesWhole(t *testing.T) {
	initTokenizer()
	if !tokenizerOK {
		t.Skip("tokenizer 没加载上")
	}
	code, err := os.ReadFile("gemini.go")
	if err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]string{
		"英文":   strings.Repeat("The model reads the attachment from the start and stops quietly when the budget runs out. ", 400),
		"中文":   strings.Repeat("附件从开头读起，额度用完就悄悄停下，后面的内容模型看不到，也不报错。", 300),
		"代码":   string(code),
		"中英混排": strings.Repeat("把历史转成 message.txt 附件，prompt 里只留一句 instruction。", 300),
	} {
		whole := len(tokenizer.Encode(s, nil, nil))
		got := countTokens(s)
		diff := got - whole
		if (name == "英文" || name == "代码") && diff != 0 {
			t.Errorf("%s：有空白可断的文本分块数应跟整段一样，分块 %d，整段 %d", name, got, whole)
		}
		if diff < 0 || diff*200 > whole {
			t.Errorf("%s：分块 %d，整段 %d", name, got, whole)
		}
	}
}

// 一整段没有空白的长串：整段数要十几秒到一分多钟（BPE 合并是平方复杂度），分块后不能这么慢。
func TestCountTokensLongRunIsFast(t *testing.T) {
	initTokenizer()
	if !tokenizerOK {
		t.Skip("tokenizer 没加载上")
	}
	t0 := time.Now()
	n := countTokens(strings.Repeat("a", 200000))
	if d := time.Since(t0); d > 3*time.Second {
		t.Errorf("20 万个 a 数了 %v", d)
	}
	if n < 24000 || n > 26000 { // 整段数是 25000
		t.Errorf("20 万个 a 数出 %d 个 token", n)
	}
	// 非 UTF-8 的字节串也得能切开，不能卡死
	if countTokens(strings.Repeat("\x80", 5000)) == 0 {
		t.Error("非 UTF-8 输入数出 0")
	}
}
