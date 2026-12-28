package app

import "strings"

// imageCompanionOpts maps MCP/API image parameters to Gemini Web's native
// BardChatUi companion options (inner[55] + inner[0][9][6][1]).
type imageCompanionOpts struct {
	Size    string // "1024x1024", "1792x1024", "1536x1024", "1024x1536", or ratio ("1:1", "16:9", "9:16", "4:3", "3:4")
	Quality string // "standard"/"1k" or "hd"/"high"/"2k"
}

func applyImageCompanion(mc *ModelConfig, opts imageCompanionOpts) {
	if mc == nil || mc.Tool != toolImage || mc.ToolOption == toolOptionGIF {
		return
	}
	var optionIDs []int
	var aspectVal interface{}
	var resVal interface{}
	switch strings.ToLower(strings.TrimSpace(opts.Size)) {
	case "1:1", "1024x1024", "512x512", "256x256", "square":
		optionIDs = append(optionIDs, 61)
		aspectVal = "1:1"
	case "9:16", "1024x1792", "portrait":
		optionIDs = append(optionIDs, 59)
		aspectVal = "9:16"
	case "3:4", "1024x1536":
		optionIDs = append(optionIDs, 60)
		aspectVal = "3:4"
	case "4:3", "1536x1024":
		optionIDs = append(optionIDs, 62)
		aspectVal = "4:3"
	case "16:9", "1792x1024", "landscape":
		optionIDs = append(optionIDs, 63)
		aspectVal = "16:9"
	}
	switch strings.ToLower(strings.TrimSpace(opts.Quality)) {
	case "1k", "standard", "medium", "low":
		optionIDs = append(optionIDs, 80)
		resVal = "1K"
	case "2k", "hd", "high":
		optionIDs = append(optionIDs, 81)
		resVal = "2K"
	}
	if len(optionIDs) == 0 {
		return
	}
	params := []interface{}{nil, aspectVal, nil, nil, resVal}
	for len(params) > 0 && params[len(params)-1] == nil {
		params = params[:len(params)-1]
	}
	mc.ToolOptions = optionIDs
	mc.MediaCompanion = []interface{}{nil, params}
}

// musicCompanionOpts maps MCP music parameters to Gemini Web's native Lyria
// companion options (inner[55] + inner[0][9][6][2]).
type musicCompanionOpts struct {
	VocalMode string // "instrumental" or "vocals"
}

func applyMusicCompanion(mc *ModelConfig, opts musicCompanionOpts) {
	if mc == nil || mc.Tool != toolMusic {
		return
	}
	var optionIDs []int
	var vocalVal interface{}
	switch strings.ToLower(strings.TrimSpace(opts.VocalMode)) {
	case "instrumental", "no_vocals", "music_only":
		optionIDs = append(optionIDs, 26)
		vocalVal = 1
	case "vocals", "vocal", "lyrics", "singing":
		optionIDs = append(optionIDs, 27)
		vocalVal = 2
	}
	if len(optionIDs) == 0 {
		return
	}
	params := []interface{}{nil, vocalVal}
	mc.ToolOptions = optionIDs
	mc.MediaCompanion = []interface{}{nil, nil, params}
}
