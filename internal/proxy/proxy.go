// Package proxy 是一个**中间代理**：进来 → 反序列化 → 分析 → 序列化 → 发上游。
//
// 定位与 ctxpipe 的区别：
//
//   - ctxpipe 是**旁路录制**：录下宿主发出去的字节，一个字不改。
//   - proxy 是**中间人**：站在宿主与上游之间，拿到请求、反序列化、
//     分析上下文构成、再序列化验发上游。
//
// 为什么要有中间代理：只有走 wire 路径，才能看到**任意宿主**发出去的
// 上下文——不用改宿主代码、不用注册插件、不用知道宿主内部状态。
//
// 铁律：**不改变请求语义**。
// 官方 SDK 的反序列化 → 序列化是往返的，但字节序可能变、未知字段可能丢。
// 所以代理默认转发**原始字节**；SDK 那条路用来做**分析**——
// 它保证我们读到的结构与官方定义一致，不是自己猜的。
package proxy

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Protocol 是代理支持的协议。
type Protocol string

const (
	// ProtocolOpenAI 是 OpenAI Chat Completions（/v1/chat/completions）。
	ProtocolOpenAI Protocol = "openai"
	// ProtocolResponses 是 OpenAI Responses（/v1/responses）。
	ProtocolResponses Protocol = "responses"
	// ProtocolAnthropic 是 Anthropic Messages（/v1/messages）。
	ProtocolAnthropic Protocol = "anthropic"
)

// ProtocolOfPath 按路径识别协议。
//
// 路径比 body 形状更硬：Anthropic 的 body 里也有 messages 数组，
// 光看形状会认错。
//
// 查询串要先剥掉——`/v1/chat/completions?foo=1` 的路径部分是
// `/v1/chat/completions`。
func ProtocolOfPath(path string) (Protocol, bool) {
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	switch {
	case hasSuffix(path, "/messages"):
		return ProtocolAnthropic, true
	case hasSuffix(path, "/responses"):
		return ProtocolResponses, true
	case hasSuffix(path, "/chat/completions"):
		return ProtocolOpenAI, true
	}
	return "", false
}

func hasSuffix(s, suffix string) bool {
	return len(s) >= len(suffix) && s[len(s)-len(suffix):] == suffix
}

// Decoder 是协议的反序列化器。
//
// 实现必须用**协议官方 SDK**——这样读到的结构与官方定义一致，
// 不是我们手搓的猜测。
type Decoder interface {
	// Protocol 返回这个解码器对应的协议。
	Protocol() Protocol
	// Decode 把请求体反序列化成协议的请求结构。
	Decode(body []byte) (any, error)
}

// Encoder 是协议的序列化器。
type Encoder interface {
	// Encode 把请求结构序列化回请求体。
	Encode(req any) ([]byte, error)
}

// AnalyzeFunc 分析一个反序列化后的请求，返回它携带的上下文概要。
//
// 代理用它把「这一轮上下文由什么组成」挂到请求上，供后续查看。
type AnalyzeFunc func(req any) (*ContextSummary, error)

// ContextSummary 是一次请求携带的上下文概要。
type ContextSummary struct {
	// Protocol 是协议。
	Protocol Protocol `json:"protocol"`
	// Model 是请求里的模型名。
	Model string `json:"model"`
	// MessageCount 是消息条数。
	MessageCount int `json:"messageCount"`
	// ToolCount 是工具定义数。
	ToolCount int `json:"toolCount"`
	// SystemChars 是系统提示词的字符数。
	SystemChars int `json:"systemChars"`
	// UserChars 是用户输入的字符数。
	UserChars int `json:"userChars"`
	// AssistantChars 是助手回复的字符数。
	AssistantChars int `json:"assistantChars"`
	// ToolChars 是工具调用与结果的字符数。
	ToolChars int `json:"toolChars"`
	// TotalChars 是全部内容的字符数。
	TotalChars int `json:"totalChars"`
}

// Registry 按协议登记解码器与编码器。
type Registry struct {
	decoders map[Protocol]Decoder
	encoders map[Protocol]Encoder
}

// NewRegistry 建一个空的登记册。
func NewRegistry() *Registry {
	return &Registry{
		decoders: map[Protocol]Decoder{},
		encoders: map[Protocol]Encoder{},
	}
}

// Register 登记一个协议的解码器与编码器。
func (r *Registry) Register(d Decoder, e Encoder) {
	r.decoders[d.Protocol()] = d
	r.encoders[d.Protocol()] = e
}

// Decoder 取某协议的反序列化器。
func (r *Registry) Decoder(p Protocol) (Decoder, bool) {
	d, ok := r.decoders[p]
	return d, ok
}

// Encoder 取某协议的序列化器。
func (r *Registry) Encoder(p Protocol) (Encoder, bool) {
	e, ok := r.encoders[p]
	return e, ok
}

// RoundTrip 走一遍官方 SDK 的反序列化 → 序列化。
//
// 用途有二：
//  1. 验证请求能被官方 SDK 正确解析——解析不了就是协议不匹配，
//     早点发现比转发到上游再报错强。
//  2. 需要改写请求时（实验性质），从这条路上改。
//
// **默认不用于转发**：往返会重排键、可能丢未知字段。
// 转发走原始字节。
func (r *Registry) RoundTrip(p Protocol, body []byte) ([]byte, any, error) {
	d, ok := r.decoders[p]
	if !ok {
		return nil, nil, fmt.Errorf("未登记协议 %s", p)
	}
	e, ok := r.encoders[p]
	if !ok {
		return nil, nil, fmt.Errorf("未登记协议 %s", p)
	}
	req, err := d.Decode(body)
	if err != nil {
		return nil, nil, fmt.Errorf("反序列化 %s 请求: %w", p, err)
	}
	out, err := e.Encode(req)
	if err != nil {
		return nil, nil, fmt.Errorf("序列化 %s 请求: %w", p, err)
	}
	return out, req, nil
}

// jsonRoundTrip 是通用 JSON 往返，用于协议尚未接 SDK 时。
//
// 官方 SDK 到位后应替换掉它——通用 JSON 不知道协议语义，
// 读到的结构只是「猜的」。
type jsonRoundTrip struct {
	p Protocol
}

// Decode 用通用 JSON 反序列化。
func (j jsonRoundTrip) Decode(body []byte) (any, error) {
	var v map[string]any
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, err
	}
	return v, nil
}

// Encode 用通用 JSON 序列化。
func (j jsonRoundTrip) Encode(req any) ([]byte, error) {
	return json.Marshal(req)
}
