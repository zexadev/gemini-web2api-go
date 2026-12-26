package app

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
)

// gemini-image 上游出错时改用文本模型出图（#134）。
//
// 上游故障时 gemini-image（mode 1 + inner[49]=14）会成批回出错话术（inner[31]），回报的模型是
// 4 Hydrogen，同模型重试救不回来。提报人同时段请求 4 Carbon、提示词直接要图，上游自己切到
// Nano Banana 出图，fetchUnrequestedMedia 照常取回（10/10）。不能把 gemini-image 的 mode 换成
// 3 / 8：付费号上 Neon / Carbon 要 inner[49]=40 才不挂，跟生图工具用的是同一个槽。

var (
	// generateWithFiles 是 callGemini 发请求用的，测试替换。
	generateWithFiles = streamGenerateWithFiles
	imageFallbackPaid = accountIsPaid
)

// parseImageFallbackModels 把 image_fallback_models 拆成模型名，逗号分隔，空项忽略。
func parseImageFallbackModels(s string) []string {
	var names []string
	for _, n := range strings.Split(s, ",") {
		if n = strings.TrimSpace(n); n != "" {
			names = append(names, n)
		}
	}
	return names
}

// imageFallbackModel 查模型表，不走 resolveModel：resolveModel 在池里没号时对要登录的模型
// 报错，启动时校验失败会把整份面板配置丢掉；而真正换模型时手上已经有号了。
func imageFallbackModel(name string) (ModelConfig, error) {
	mc, ok := Models[name]
	switch {
	case !ok:
		return ModelConfig{}, fmt.Errorf("unknown model %s", name)
	case mc.Retired != "":
		return ModelConfig{}, fmt.Errorf("%s is retired", name)
	case mc.Tool != 0:
		return ModelConfig{}, fmt.Errorf("%s is not a text model", name)
	}
	return mc, nil
}

// pruneImageFallbackModels 启动时去掉表里已经没有、已下线或不是文本模型的名字：不然存过的
// 配置校验失败，整份面板配置都会被丢掉（跟 replaceRetiredDefault 同一个原因）。
// 写 stderr 不走 logf，理由同 replaceRetiredDefault。
func pruneImageFallbackModels(c *RuntimeConfig) {
	var keep []string
	for _, name := range parseImageFallbackModels(c.ImageFallbackModels) {
		if _, err := imageFallbackModel(name); err != nil {
			fmt.Fprintf(os.Stderr, "[config] image_fallback_models 去掉 %s：%v\n", name, err)
			continue
		}
		keep = append(keep, name)
	}
	c.ImageFallbackModels = strings.Join(keep, ",")
}

func validateImageFallbackModels(s string) error {
	for _, name := range parseImageFallbackModels(s) {
		if _, err := imageFallbackModel(name); err != nil {
			return fmt.Errorf("image_fallback_models: %v", err)
		}
	}
	return nil
}

// imageFallbackEligible：只管静态图。动图走异步链路，换文本模型能不能出动图没验过。
func imageFallbackEligible(mc ModelConfig) bool {
	return mc.Tool == toolImage && mc.ToolOption == 0 &&
		len(parseImageFallbackModels(rtCfg().ImageFallbackModels)) > 0
}

// imageFallbackPrompt：文本模型只在提示词明说要图时才切去生图，而发给 gemini-image 的
// 提示词常常只是画面描述（"a cat in the rain"）。若已带明确生图动词前缀，不再重复叠加。
var explicitImagePromptRe = regexp.MustCompile(`(?i)^(generate|create|draw|make)\s+(an?\s+)?(image|picture|illustration|photo)\b`)

func imageFallbackPrompt(prompt string) string {
	trimmed := strings.TrimSpace(prompt)
	if explicitImagePromptRe.MatchString(trimmed) || strings.HasPrefix(strings.ToLower(trimmed), "draw ") {
		return trimmed
	}
	return "Generate an image: " + trimmed
}

// noteEmitted 记下回调有没有往客户端写过东西。fn 为 nil 时原样返回 nil：
// 有没有回调决定了走不走流式解析，不能因为包一层就变了。
func noteEmitted(fn func(string), emitted *atomic.Bool) func(string) {
	if fn == nil {
		return nil
	}
	return func(s string) {
		emitted.Store(true)
		fn(s)
	}
}

// shouldImageFallback：只在出错话术（重试已用完）时换。拒答是 200 带正文，走不到这里；
// 空响应、超时、cookie 失效换模型也没用。已经往客户端写过东西（思考链也算）就不换，
// 否则客户端会收到两个模型拼在一起的内容。
func shouldImageFallback(mc ModelConfig, err error, emitted bool) bool {
	return imageFallbackEligible(mc) && !emitted && errors.Is(err, errUpstreamFailureReply)
}

// imageFallback 按 image_fallback_models 的顺序改用文本模型重发，拿到图就返回。
//
// 只在付费号上换，并且固定用刚才出错的那个号：免费号请求 Carbon / Neon 实际给的是
// Hydrogen（2026-11-19 实测），换了也是同一个模型；让池子另挑号可能挑到免费号。
// 换过去的请求不传回调：没拿到图就要接着换下一个，中途不能往客户端写东西。
// 回了文字没出图（拒答、反问、只描述了画面）按失败算：客户端要的是图。
func imageFallback(prompt, latest string, images []pendingUpload, failed *StreamResult, cause error) (string, *StreamResult, error) {
	if failed == nil || failed.AccountID == 0 || !imageFallbackPaid(failed.AccountID, failed.ProxyID) {
		return "", failed, cause
	}
	var notes []string
	for _, name := range parseImageFallbackModels(rtCfg().ImageFallbackModels) {
		mc, err := imageFallbackModel(name)
		if err != nil {
			notes = append(notes, err.Error())
			continue
		}
		mc.PinAccountID = failed.AccountID
		// 回报的是 Nano Banana 才对，strict_model 会把它当成降级
		mc.Upstream = ""
		logf("[image_fallback] gemini-image 上游出错，改用 %s 出图（账号 #%d）", name, failed.AccountID)
		res, err := generateWithFiles(imageFallbackPrompt(prompt), imageFallbackPrompt(latest), mc, images, nil, nil)
		if err != nil {
			notes = append(notes, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		var arts []MediaArtifact
		for _, a := range res.Artifacts {
			if strings.HasPrefix(a.Mime, "image/") {
				arts = append(arts, a)
			}
		}
		if len(arts) == 0 {
			why := fmt.Sprintf("no image (upstream %q: %q)", res.UpstreamModel, truncate(extractResponseText(res.Raw), 120))
			if res.MediaErr != nil {
				why = fmt.Sprintf("image retrieval failed: %v", res.MediaErr)
			}
			notes = append(notes, name+": "+why)
			continue
		}
		res.Artifacts = arts
		logf("[image_fallback] %s 出图成功（上游回报 %s）", name, res.UpstreamModel)
		return appendArtifactMarkdown(extractResponseText(res.Raw), arts), res, nil
	}
	return "", failed, fmt.Errorf("%w; image fallback failed: %s", cause, strings.Join(notes, "; "))
}
