package app

import "strings"

// 客户端的思考强度参数（#131）：reasoning_effort（Chat Completions）、reasoning.effort（Responses）、
// generationConfig.thinkingConfig.thinkingLevel / thinkingBudget（Gemini 原生）。
//
// 只在同一模型的普通版和 -thinking 版之间切。中档（线值 4）只在 Argon 上有抓包，Hydrogen 上没验过，
// 付费号上不带 inner[49]=40 会不会挂也没测，所以 medium 不映射。

type thinkingChoice int

const (
	thinkingAsModel thinkingChoice = iota // 不改，按模型名
	thinkingOff
	thinkingHigh
)

// effortThinking：medium 是 OpenAI 的默认值，有的客户端什么都没选也会发，按「不改」处理。
// 认不出的值同样不改。
func effortThinking(effort string) thinkingChoice {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "none", "minimal", "low":
		return thinkingOff
	case "high", "xhigh":
		return thinkingHigh
	}
	return thinkingAsModel
}

// geminiThinking：thinkingLevel 有值就按它；否则看 thinkingBudget，0 = 关、正数 = 开、
// -1（动态）或没传 = 不改。
func geminiThinking(level string, budget *int) thinkingChoice {
	if strings.TrimSpace(level) != "" {
		return effortThinking(level)
	}
	switch {
	case budget == nil || *budget < 0:
		return thinkingAsModel
	case *budget == 0:
		return thinkingOff
	}
	return thinkingHigh
}

// withThinking 按 choice 换成同名模型的普通版或 -thinking 版，换的是整份 ModelConfig：要不要登录、
// 回报名、防挂起补槽都跟着那一版走。没有对应的版本，或那一版现在用不了（池里没号时 -thinking
// 要登录），就原样返回：这个参数不该让本来能跑的请求失败。
func withThinking(name string, mc ModelConfig, choice thinkingChoice) ModelConfig {
	if choice == thinkingAsModel {
		return mc
	}
	base := name
	for _, suffix := range []string{"-thinking-medium", "-thinking"} {
		if strings.HasSuffix(name, suffix) {
			base = strings.TrimSuffix(name, suffix)
			break
		}
	}
	target := base
	if choice == thinkingHigh {
		target = base + "-thinking"
	}
	if target == name {
		return mc
	}
	_, tmc, err := resolveModel(target)
	if err != nil {
		return mc
	}
	logf("[thinking] 按请求的思考强度把 %s 换成 %s", name, target)
	return tmc
}
