package tokenizer

import (
	"encoding/base64"
	"encoding/json"
	"strings"
)

// MediaKind 是多模态输入的种类。
type MediaKind string

const (
	MediaImage MediaKind = "image"
	MediaAudio MediaKind = "audio"
	MediaFile  MediaKind = "file"
)

// MediaPart 是一块多模态输入及其 token 开销。
//
// Exact 为 false 表示这一块只能估算（例如远程 URL 的图片拿不到尺寸，
// 或非 WAV 音频只能按字节推算）。
type MediaPart struct {
	Kind   MediaKind
	Tokens int
	Exact  bool
	Detail string
	Width  int
	Height int
	Format string
	Name   string
}

// Breakdown 是 prompt token 的分项。
//
// 总数 = Text + Image + Audio + File。
// OpenAI 的 prompt_tokens_details 里没有 file 字段，provider 上报时把
// File 并入 Text ——这样 details 的四项相加正好等于 prompt_tokens。
type Breakdown struct {
	Text  int
	Image int
	Audio int
	File  int
	Total int
	Exact bool
}

// MediaPartsOf 只取出 content 里的多模态块（丢弃文本）。
//
// 分析器用它把图片/音频/文件单独列成成分项——
// 它们各有自己的 token 规则，混进文本会让「按成分归因」失真。
func MediaPartsOf(v any) []MediaPart {
	_, media := ContentParts(v)
	return media
}

// contentMessage 是参与 prompt token 计算的一条消息。
//
// Media 承载多模态块：文本进 Content，图片/音频/文件单独计量。
type contentMessage struct {
	Role       string
	Content    string
	Name       string
	ToolCallID string
	ToolCalls  json.RawMessage
	Media      []MediaPart
	// CacheBreakpoint 标记这条消息的内容块带显式缓存断点。
	CacheBreakpoint bool
}

// ContentParts 从 content 值里解析出文本与多模态块。
//
// 这是 provider 与分析器共用的唯一入口——两边必须用同一套解析，
// 否则多模态请求的 token 复算就会对不上。
//
// 覆盖 Chat Completions / Responses / Anthropic 三套协议的块类型：
//
//	Chat Completions: text / image_url / input_audio / file / refusal
//	Responses:        input_text / output_text / input_image / input_file / input_audio
//	Anthropic:        text / image / document / tool_result
func ContentParts(v any) (string, []MediaPart) {
	switch t := v.(type) {
	case string:
		return t, nil
	case []any:
		var texts []string
		var media []MediaPart
		for _, item := range t {
			im, _ := item.(map[string]any)
			if im == nil {
				continue
			}
			switch im["type"] {
			case "text", "input_text", "output_text":
				texts = append(texts, toString(im["text"]))
			case "thinking":
				texts = append(texts, toString(im["thinking"]))
			case "refusal":
				texts = append(texts, toString(im["refusal"]))
			case "tool_result":
				s, m := ContentParts(im["content"])
				texts = append(texts, s)
				media = append(media, m...)
			case "image_url":
				media = append(media, imagePartOpenAI(im))
			case "input_image":
				media = append(media, imagePartResponses(im))
			case "image":
				media = append(media, imagePartAnthropic(im))
			case "input_audio":
				media = append(media, audioPart(im))
			case "file", "input_file":
				media = append(media, filePart(im))
			}
		}
		return strings.Join(texts, "\n"), media
	default:
		return "", nil
	}
}

// imagePartOpenAI 处理 Chat Completions 的 {"type":"image_url","image_url":{"url","detail"}}。
func imagePartOpenAI(im map[string]any) MediaPart {
	iu, _ := im["image_url"].(map[string]any)
	url := toString(iu["url"])
	detail := toString(iu["detail"])
	if detail == "" {
		detail = string(DetailAuto)
	}
	return imagePart(url, detail)
}

// imagePartResponses 处理 Responses 的 {"type":"input_image","image_url":"...","detail":"..."}。
func imagePartResponses(im map[string]any) MediaPart {
	url := toString(im["image_url"])
	if url == "" {
		// 兼容嵌套写法 {"image_url":{"url":...}}
		if iu, ok := im["image_url"].(map[string]any); ok {
			url = toString(iu["url"])
		}
	}
	detail := toString(im["detail"])
	if detail == "" {
		detail = string(DetailAuto)
	}
	return imagePart(url, detail)
}

// imagePartAnthropic 处理 Anthropic 的 {"type":"image","source":{...}}。
//
// Anthropic 的图片 token 规则与 OpenAI 不同：ceil(w×h/750)，
// 且最长边不超过 1568px、总像素不超过 1.15MP。
func imagePartAnthropic(im map[string]any) MediaPart {
	src, _ := im["source"].(map[string]any)
	url := toString(src["url"])
	if data := toString(src["data"]); data != "" {
		mediaType := toString(src["media_type"])
		url = "data:" + mediaType + ";base64," + data
	}
	info := ParseImageURL(url)
	detail := string(DetailAuto)
	tokens := AnthropicImageTokens(info.Width, info.Height)
	return MediaPart{
		Kind:   MediaImage,
		Tokens: tokens,
		Exact:  true,
		Detail: detail,
		Width:  info.Width,
		Height: info.Height,
		Format: info.Format,
	}
}

func imagePart(url, detail string) MediaPart {
	info := ParseImageURL(url)
	return MediaPart{
		Kind:   MediaImage,
		Tokens: ImageTokens(info.Width, info.Height, ImageDetail(detail)),
		Exact:  true,
		Detail: detail,
		Width:  info.Width,
		Height: info.Height,
		Format: info.Format,
	}
}

// audioPart 处理 {"type":"input_audio","input_audio":{"data","format"}}
// 与 Responses 的 {"type":"input_audio","data","format"}。
func audioPart(im map[string]any) MediaPart {
	data, format := "", ""
	if ia, ok := im["input_audio"].(map[string]any); ok {
		data = toString(ia["data"])
		format = toString(ia["format"])
	}
	if data == "" {
		data = toString(im["data"])
	}
	if format == "" {
		format = toString(im["format"])
	}
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(data)
		if err != nil {
			raw = nil
		}
	}
	tokens, exact := AudioTokens(raw, format)
	return MediaPart{
		Kind:   MediaAudio,
		Tokens: tokens,
		Exact:  exact,
		Format: format,
	}
}

// filePart 处理 {"type":"file","file":{"file_data","filename"}} 与 Responses 写法。
func filePart(im map[string]any) MediaPart {
	data, name := "", ""
	if f, ok := im["file"].(map[string]any); ok {
		data = toString(f["file_data"])
		name = toString(f["filename"])
	}
	if data == "" {
		data = toString(im["file_data"])
	}
	if name == "" {
		name = toString(im["filename"])
	}
	raw := decodeFileData(data)
	tokens, exact := FileTokens(raw, name)
	return MediaPart{
		Kind:   MediaFile,
		Tokens: tokens,
		Exact:  exact,
		Name:   name,
		Format: fileFormat(name),
	}
}

func decodeFileData(data string) []byte {
	if data == "" {
		return nil
	}
	if strings.HasPrefix(data, "data:") {
		if idx := strings.Index(data, ","); idx >= 0 {
			data = data[idx+1:]
		}
	}
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		raw, _ = base64.RawStdEncoding.DecodeString(data)
	}
	return raw
}

func fileFormat(name string) string {
	if idx := strings.LastIndex(name, "."); idx >= 0 && idx+1 < len(name) {
		return strings.ToLower(name[idx+1:])
	}
	return ""
}

// Anthropic 图片 token：28×28 像素一个 patch，tokens = ceil(w/28) × ceil(h/28)。
//
// 图像先右下补齐到 28 的倍数再折算——等价于向上取整除法。
// 标准档最长边 1568px，最多 1568 个视觉 token；超限自动降采样。
//
// 官方例子：200×200 → 64；1000×1000 → 1296；1920×1080 → 降为 1456×819 = 1560。
const (
	anthropicPatchSize     = 28
	anthropicMaxEdge       = 1568
	anthropicMaxVisualToks = 1568
)

// AnthropicImageTokens 按 Anthropic 的规则计算图片 token。
//
// 尺寸未知时返回 0，调用方据此标注不精确。
func AnthropicImageTokens(width, height int) int {
	if width <= 0 || height <= 0 {
		return 0
	}
	w, h := width, height
	// 最长边缩到 1568
	if max(w, h) > anthropicMaxEdge {
		scale := float64(anthropicMaxEdge) / float64(max(w, h))
		w = int(float64(w) * scale)
		h = int(float64(h) * scale)
	}
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	tokens := ((w + anthropicPatchSize - 1) / anthropicPatchSize) * ((h + anthropicPatchSize - 1) / anthropicPatchSize)
	// 视觉 token 上限
	if tokens > anthropicMaxVisualToks {
		tokens = anthropicMaxVisualToks
	}
	return tokens
}

// BreakdownOf 计算一组消息加工具定义的 prompt token 分项。
func BreakdownOf(messages []Message, toolsJSON string) Breakdown {
	b := Breakdown{Exact: true}
	for _, m := range messages {
		b.Total += TokensPerMessage
		b.Text += TokensPerMessage
		if m.Content != "" {
			n, ok := Count(m.Content)
			if !ok {
				b.Exact = false
			}
			b.Text += n
			b.Total += n
		}
		for _, md := range m.Media {
			if !md.Exact {
				b.Exact = false
			}
			switch md.Kind {
			case MediaImage:
				b.Image += md.Tokens
			case MediaAudio:
				b.Audio += md.Tokens
			case MediaFile:
				b.File += md.Tokens
			default:
				b.Text += md.Tokens
			}
			b.Total += md.Tokens
		}
		if m.Name != "" {
			b.Total += TokensPerName
			n, ok := Count(m.Name)
			if !ok {
				b.Exact = false
			}
			b.Text += n
			b.Total += n
		}
		if len(m.ToolCalls) > 0 {
			n, ok := Count(string(m.ToolCalls))
			if !ok {
				b.Exact = false
			}
			b.Text += n
			b.Total += n
		}
		if m.ToolCallID != "" {
			n, ok := Count(m.ToolCallID)
			if !ok {
				b.Exact = false
			}
			b.Text += n
			b.Total += n
		}
	}
	b.Total += AssistantPriming
	b.Text += AssistantPriming

	if toolsJSON != "" {
		n, ok := Count(toolsJSON)
		if !ok {
			b.Exact = false
		}
		b.Text += n
		b.Total += n
	}
	return b
}
