package app

import (
	"os"
	"strings"
	"testing"
	"time"
)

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
