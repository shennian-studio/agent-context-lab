package tokenizer

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
)

// 图片 token 计算规则（OpenAI vision guide）。
//
// detail=high：先把图缩到 2048×2048 内，再把最短边缩到 768px，
// 然后按 512×512 切 tile，tokens = 170×tiles + 85。
// detail=low：固定 85 token（512×512 低分辨率版）。
// detail=auto：等价于 low（模型自动选择的保守上界）。
// detail=original：不缩放，按原图切 tile。
const (
	imageLowTokens      = 85
	imageHighBaseTokens = 85
	imageTileTokens     = 170
	imageTileSize       = 512
	imageMaxDimension   = 2048
	imageMinShortSide   = 768
)

// ImageDetail 是图片处理档位。
type ImageDetail string

const (
	DetailAuto     ImageDetail = "auto"
	DetailLow      ImageDetail = "low"
	DetailHigh     ImageDetail = "high"
	DetailOriginal ImageDetail = "original"
)

// ImageTokens 按 OpenAI 的规则计算图片占用的 token 数。
//
// width/height 为 0 时无法确定尺寸（例如传入的是远程 URL 而非 base64），
// 此时按 detail=low 计算——这是模型在拿不到尺寸时的保守行为。
func ImageTokens(width, height int, detail ImageDetail) int {
	switch detail {
	case DetailHigh, DetailOriginal:
		if width <= 0 || height <= 0 {
			return imageLowTokens
		}
		w, h := width, height
		if detail == DetailHigh {
			w, h = fitImage(w, h)
		}
		tiles := ((w + imageTileSize - 1) / imageTileSize) * ((h + imageTileSize - 1) / imageTileSize)
		return imageTileTokens*tiles + imageHighBaseTokens
	default:
		return imageLowTokens
	}
}

// fitImage 复现 OpenAI 的缩放规则：先缩到 2048×2048 内，再把最短边拉到 768px。
func fitImage(w, h int) (int, int) {
	if w <= 0 || h <= 0 {
		return w, h
	}
	// 1. 缩到 2048×2048 内（等比，不放大）
	if w > imageMaxDimension || h > imageMaxDimension {
		scale := float64(imageMaxDimension) / float64(max(w, h))
		w = int(float64(w) * scale)
		h = int(float64(h) * scale)
	}
	// 2. 最短边缩到 768px
	short := min(w, h)
	if short < imageMinShortSide {
		scale := float64(imageMinShortSide) / float64(short)
		w = int(float64(w) * scale)
		h = int(float64(h) * scale)
	}
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	return w, h
}

// ImageInfo 是从图片数据里解出的信息。
type ImageInfo struct {
	Width  int
	Height int
	Format string
}

// ParseImageURL 解析图片引用。
//
// 支持三种形态：
//   - data URL：base64 内联，可以解出真实尺寸
//   - 远程 URL：拿不到尺寸，Width/Height 为 0
//   - 裸 base64：同样可以解出尺寸
func ParseImageURL(raw string) ImageInfo {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ImageInfo{}
	}
	if strings.HasPrefix(s, "data:") {
		// data:image/png;base64,XXXX
		idx := strings.Index(s, ",")
		if idx < 0 {
			return ImageInfo{}
		}
		meta, payload := s[:idx], s[idx+1:]
		if !strings.Contains(meta, "base64") {
			return ImageInfo{}
		}
		data, err := base64.StdEncoding.DecodeString(payload)
		if err != nil {
			// 容忍无 padding 的 base64
			data, err = base64.RawStdEncoding.DecodeString(payload)
			if err != nil {
				return ImageInfo{}
			}
		}
		return decodeImageSize(data)
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		if _, err := url.Parse(s); err != nil {
			return ImageInfo{}
		}
		return ImageInfo{Format: "remote"}
	}
	// 裸 base64
	if data, err := base64.StdEncoding.DecodeString(s); err == nil {
		return decodeImageSize(data)
	}
	return ImageInfo{}
}

// decodeImageSize 从图片字节里读出尺寸。支持 PNG / JPEG / GIF / WebP。
func decodeImageSize(data []byte) ImageInfo {
	switch {
	case len(data) >= 24 && bytes.Equal(data[1:4], []byte("PNG")):
		w := int(binary.BigEndian.Uint32(data[16:20]))
		h := int(binary.BigEndian.Uint32(data[20:24]))
		return ImageInfo{Width: w, Height: h, Format: "png"}
	case len(data) >= 10 && bytes.Equal(data[:3], []byte("GIF")):
		w := int(binary.LittleEndian.Uint16(data[6:8]))
		h := int(binary.LittleEndian.Uint16(data[8:10]))
		return ImageInfo{Width: w, Height: h, Format: "gif"}
	case len(data) >= 30 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		return webpSize(data)
	case len(data) >= 4 && bytes.Equal(data[:2], []byte{0xFF, 0xD8}):
		return jpegSize(data)
	default:
		return ImageInfo{}
	}
}

func jpegSize(data []byte) ImageInfo {
	i := 2
	for i+9 < len(data) {
		if data[i] != 0xFF {
			i++
			continue
		}
		marker := data[i+1]
		// SOF0..SOF15，排除 DHT(C4)/JPGA(C8)/DAC(CC)
		if marker >= 0xC0 && marker <= 0xCF && marker != 0xC4 && marker != 0xC8 && marker != 0xCC {
			h := int(binary.BigEndian.Uint16(data[i+5 : i+7]))
			w := int(binary.BigEndian.Uint16(data[i+7 : i+9]))
			return ImageInfo{Width: w, Height: h, Format: "jpeg"}
		}
		segLen := int(binary.BigEndian.Uint16(data[i+2 : i+4]))
		if segLen < 2 {
			break
		}
		i += 2 + segLen
	}
	return ImageInfo{Format: "jpeg"}
}

func webpSize(data []byte) ImageInfo {
	switch string(data[12:16]) {
	case "VP8 ":
		if len(data) >= 30 {
			w := int(binary.LittleEndian.Uint16(data[26:28]) & 0x3FFF)
			h := int(binary.LittleEndian.Uint16(data[28:30]) & 0x3FFF)
			return ImageInfo{Width: w, Height: h, Format: "webp"}
		}
	case "VP8L":
		if len(data) >= 25 {
			b := binary.LittleEndian.Uint32(data[21:25])
			w := int(b&0x3FFF) + 1
			h := int((b>>14)&0x3FFF) + 1
			return ImageInfo{Width: w, Height: h, Format: "webp"}
		}
	case "VP8X":
		if len(data) >= 30 {
			w := int(data[24]) | int(data[25])<<8 | int(data[26])<<16
			h := int(data[27]) | int(data[28])<<8 | int(data[29])<<16
			return ImageInfo{Width: w, Height: h, Format: "webp"}
		}
	}
	return ImageInfo{Format: "webp"}
}

// 音频 token 估算。
//
// OpenAI 的音频输入计费按秒（transcription 路径是 100 token/秒）。
// 16kHz 单声道 16bit = 32000 字节/秒 → 320 字节/token。
const (
	audioBytesPerToken   = 320
	audioTokensPerSecond = 100
)

// AudioTokens 估算音频输入的 token 数。
//
// WAV 可以从文件头算出精确时长；其他格式按字节数估算。
// 返回的第二个值表示是否为精确值（false = 按字节估算）。
func AudioTokens(data []byte, format string) (int, bool) {
	if len(data) == 0 {
		return 0, true
	}
	if strings.EqualFold(format, "wav") || bytes.Equal(data[:min(4, len(data))], []byte("RIFF")) {
		if dur, ok := wavDurationSeconds(data); ok {
			return int(dur*audioTokensPerSecond + 0.5), true
		}
	}
	return len(data) / audioBytesPerToken, false
}

// wavDurationSeconds 从 WAV 文件头算出时长（秒）。
func wavDurationSeconds(data []byte) (float64, bool) {
	if len(data) < 44 || !bytes.Equal(data[:4], []byte("RIFF")) || !bytes.Equal(data[8:12], []byte("WAVE")) {
		return 0, false
	}
	var byteRate int
	i := 12
	for i+8 <= len(data) {
		id := string(data[i : i+4])
		size := int(binary.LittleEndian.Uint32(data[i+4 : i+8]))
		if id == "fmt " && i+8+12 <= len(data) {
			byteRate = int(binary.LittleEndian.Uint32(data[i+8+8 : i+8+12]))
		}
		if id == "data" {
			if byteRate <= 0 {
				return 0, false
			}
			return float64(size) / float64(byteRate), true
		}
		i += 8 + size
		if size%2 == 1 {
			i++
		}
	}
	return 0, false
}

// FileTokens 估算文件输入的 token 数。
//
// 纯文本文件按分词计；其他类型按字节估算并明确标注不精确。
func FileTokens(data []byte, filename string) (int, bool) {
	if isTextFile(filename, data) {
		n, ok := Count(string(data))
		return n, ok
	}
	return len(data) / audioBytesPerToken, false
}

func isTextFile(filename string, data []byte) bool {
	lower := strings.ToLower(filename)
	for _, ext := range []string{".txt", ".md", ".json", ".csv"} {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	// 无扩展名时按「可打印字节比例」判断
	if filename == "" && len(data) > 0 {
		printable := 0
		for _, b := range data {
			if b == '\n' || b == '\r' || b == '\t' || (b >= 0x20 && b < 0x7F) {
				printable++
			}
		}
		return printable*10 >= len(data)*9
	}
	return false
}

// DescribeImageTokens 说明图片 token 的构成，便于报告里展示。
func DescribeImageTokens(info ImageInfo, detail ImageDetail) string {
	if info.Width > 0 {
		return fmt.Sprintf("%s %dx%d detail=%s", info.Format, info.Width, info.Height, detail)
	}
	return fmt.Sprintf("%s 尺寸未知 detail=%s", info.Format, detail)
}
