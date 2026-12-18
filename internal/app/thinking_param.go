package app

import "strings"

// 客户端的思考强度参数（#131）：reasoning_effort（Chat Completions）、reasoning.effort（Responses）、
// generationConfig.thinkingConfig.thinkingLevel / thinkingBudget（Gemini 原生）。
//
// 只在同一模型的普通版和 -thinking 版之间切。中档（线值 4）由支持它的模型映射到
// -thinking-medium；Helium / Neon 的中档由 Gemini 网页端的已登录账号实测。

type thinkingChoice int

const (
	thinkingAsModel thinkingChoice = iota // 不改，按模型名
	thinkingOff
	thinkingMid // maps to ThinkWire=thinkingMedium (4)
	thinkingHigh
)

// effortThinking：低档用普通版，中档用 -thinking-medium（线值 4），高档用 -thinking（线值 2）。
// 认不出的值不改。
func effortThinking(effort string) thinkingChoice {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "none", "minimal", "low":
		return thinkingOff
	case "medium":
		return thinkingMid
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
	switch choice {
	case thinkingMid:
		target = base + "-thinking-medium"
	case thinkingHigh:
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
