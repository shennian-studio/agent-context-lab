// ctxpipe —— 本地上下文录制管道。
//
// 把 agent 宿主的模型请求指向本进程，即可录下「真正组装完、准备发出去」的请求体。
// 与从会话文件重建上下文不同：这里看到的是线上格式的真值，不做任何推测。
//
// 用法:
//
//	# 录制并转发到真实上游
//	ctxpipe --listen 127.0.0.1:8787 --upstream https://api.openai.com --out ~/.ctxlab/captures
//
//	# 只录制，用罐头响应回复（离线实验 / 不花钱）
//	ctxpipe --listen 127.0.0.1:8787 --mock --out ~/.ctxlab/captures
//
// 安全边界：Authorization 等凭证头一律不落盘；请求体中的密钥形态字段会被打码。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type capture struct {
	Seq       int             `json:"seq"`
	Timestamp string          `json:"timestamp"`
	Method    string          `json:"method"`
	Path      string          `json:"path"`
	Model     string          `json:"model"`
	Protocol  string          `json:"protocol"`
	Stream    bool            `json:"stream"`
	Messages  int             `json:"messages"`
	Tools     int             `json:"tools"`
	BodyBytes int             `json:"bodyBytes"`
	Request   json.RawMessage `json:"request"`
	Status    int             `json:"status"`
	Response  json.RawMessage `json:"response,omitempty"`
	RespBytes int             `json:"responseBytes,omitempty"`
	Truncated bool            `json:"truncated,omitempty"`
}

type pipe struct {
	upstream  *url.URL
	client    *http.Client
	out       *os.File
	mu        sync.Mutex
	seq       int
	mock      bool
	mockText  string
	mockTool  string
	mockTurns int
	toolRound int
	redact    bool
	maxResp   int
	recordHdr bool
}

func main() {
	listen := flag.String("listen", "127.0.0.1:8787", "监听地址")
	upstream := flag.String("upstream", "", "上游 base URL（不转发时可不填）")
	outDir := flag.String("out", "", "录制输出目录（不填则不落盘）")
	mock := flag.Bool("mock", false, "用罐头响应回复，不转发")
	mockText := flag.String("mock-text", "[ctxpipe] 收到", "罐头回复文本")
	mockTool := flag.String("mock-tool", "", "工具名（多轮叠加：每轮返回一个 tool_call，工具结果自动回传）")
	mockTurns := flag.Int("mock-turns", 3, "工具调用轮数（第 N 轮后停止，返回文本）")
	noRedact := flag.Bool("no-redact", false, "不脱敏请求体（危险，仅离线实验用）")
	flag.Parse()

	p := &pipe{
		mock:      *mock,
		mockText:  *mockText,
		mockTool:  *mockTool,
		mockTurns: *mockTurns,
		redact:    !*noRedact,
		maxResp:   256 << 10,
		client:    &http.Client{Timeout: 10 * time.Minute},
	}

	if *upstream != "" {
		u, err := url.Parse(*upstream)
		if err != nil {
			log.Fatalf("上游 URL 无效: %v", err)
		}
		p.upstream = u
	} else if !*mock {
		log.Fatal("需要 --upstream，或使用 --mock")
	}

	if *outDir != "" {
		if err := os.MkdirAll(*outDir, 0o700); err != nil {
			log.Fatalf("创建输出目录失败: %v", err)
		}
		name := fmt.Sprintf("capture-%s.jsonl", time.Now().Format("20060102-150405"))
		f, err := os.OpenFile(filepath.Join(*outDir, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			log.Fatalf("打开录制文件失败: %v", err)
		}
		p.out = f
		log.Printf("录制到 %s", filepath.Join(*outDir, name))
	}

	srv := &http.Server{
		Addr:    *listen,
		Handler: p,
	}
	log.Printf("ctxpipe 监听 %s（mock=%v upstream=%s）", *listen, *mock, *upstream)
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}

func (p *pipe) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read body", http.StatusBadRequest)
		return
	}
	r.Body.Close()

	protocol, model, stream, nMsg, nTools := inspect(body)
	rec := capture{
		Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
		Method:    r.Method,
		Path:      r.URL.Path,
		Model:     model,
		Protocol:  protocol,
		Stream:    stream,
		Messages:  nMsg,
		Tools:     nTools,
		BodyBytes: len(body),
	}

	recBody := body
	if p.redact {
		recBody = redactKeys(body)
	}
	if json.Valid(recBody) {
		rec.Request = json.RawMessage(recBody)
	} else {
		rec.Request = json.RawMessage(fmt.Sprintf("%q", string(recBody)))
	}

	if p.mock {
		rec.Status = 200
		fmt.Fprintf(os.Stderr, "[ctxpipe] mock request model=%s msgs=%d toolRound=%d\n", rec.Model, rec.Messages, p.toolRound)
		if p.mockTool != "" && p.toolRound < p.mockTurns {
			p.toolRound++
			p.serveMockTool(w, rec)
		} else {
			p.serveMock(w, rec)
		}
		p.write(rec)
		return
	}

	upReq, err := http.NewRequestWithContext(r.Context(), r.Method, p.target(r.URL), strings.NewReader(string(body)))
	if err != nil {
		http.Error(w, "build upstream request", http.StatusBadGateway)
		return
	}
	for k, vs := range r.Header {
		for _, v := range vs {
			upReq.Header.Add(k, v)
		}
	}
	upReq.Host = p.upstream.Host

	resp, err := p.client.Do(upReq)
	if err != nil {
		rec.Status = 502
		p.write(rec)
		http.Error(w, "upstream: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	rec.Status = resp.StatusCode
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)

	// 边转发边录制响应（上限截断）
	var buf strings.Builder
	flusher, _ := w.(http.Flusher)
	n, _ := io.Copy(&flushWriter{w: w, f: flusher}, io.TeeReader(resp.Body, &buf))
	rec.RespBytes = int(n)
	if rec.RespBytes > p.maxResp {
		rec.Response = json.RawMessage(fmt.Sprintf("%q", buf.String()[:p.maxResp]))
		rec.Truncated = true
	} else if json.Valid([]byte(buf.String())) {
		rec.Response = json.RawMessage(buf.String())
	} else {
		rec.Response = json.RawMessage(fmt.Sprintf("%q", buf.String()))
	}
	p.write(rec)
}

func (p *pipe) target(u *url.URL) string {
	base := strings.TrimSuffix(p.upstream.String(), "/")
	path := u.Path
	// 上游已带路径前缀时不重复拼接
	if p.upstream.Path != "" && p.upstream.Path != "/" {
		base = strings.TrimSuffix(base, p.upstream.Path)
	}
	q := ""
	if u.RawQuery != "" {
		q = "?" + u.RawQuery
	}
	return base + path + q
}

func (p *pipe) write(rec capture) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seq++
	rec.Seq = p.seq
	if p.out == nil {
		return
	}
	b, _ := json.Marshal(rec)
	p.out.Write(append(b, '\n'))
	p.out.Sync()
}

func (p *pipe) serveMock(w http.ResponseWriter, rec capture) {
	switch rec.Protocol {
	case "anthropic":
		if rec.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			for _, ev := range anthropicStream(rec.Model, p.mockText) {
				fmt.Fprint(w, ev)
			}
		} else {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(200)
			w.Write(anthropicJSON(rec.Model, p.mockText))
		}
	default:
		if rec.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			for _, ev := range openaiStream(rec.Model, p.mockText) {
				fmt.Fprint(w, ev)
			}
		} else {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(200)
			w.Write(openaiJSON(rec.Model, p.mockText))
		}
	}
}

func inspect(body []byte) (protocol, model string, stream bool, nMsg, nTools int) {
	var m map[string]any
	if json.Unmarshal(body, &m) != nil {
		return "unknown", "", false, 0, 0
	}
	if v, ok := m["model"].(string); ok {
		model = v
	}
	if v, ok := m["stream"].(bool); ok {
		stream = v
	}
	if arr, ok := m["messages"].([]any); ok {
		nMsg = len(arr)
	}
	if arr, ok := m["tools"].([]any); ok {
		nTools = len(arr)
	}
	_, hasSystem := m["system"]
	_, hasMax := m["max_tokens"]
	switch {
	case hasSystem && hasMax:
		protocol = "anthropic"
	case nMsg > 0:
		protocol = "openai"
	default:
		protocol = "unknown"
	}
	return
}

// 密钥形态字段打码：值不落盘，只留字段名与长度。
var secretKeys = map[string]bool{
	"api_key": true, "apikey": true, "key": true, "token": true,
	"access_token": true, "refresh_token": true, "password": true,
	"secret": true, "authorization": true, "auth": true,
}

func redactKeys(body []byte) []byte {
	var v any
	if json.Unmarshal(body, &v) != nil {
		return body
	}
	redactValue(v)
	out, err := json.Marshal(v)
	if err != nil {
		return body
	}
	return out
}

func redactValue(v any) {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			if secretKeys[strings.ToLower(k)] {
				if s, ok := val.(string); ok {
					t[k] = fmt.Sprintf("<redacted:%d>", len(s))
				} else {
					t[k] = "<redacted>"
				}
				continue
			}
			redactValue(val)
		}
	case []any:
		for _, e := range t {
			redactValue(e)
		}
	}
}

func openaiJSON(model, text string) []byte {
	return []byte(fmt.Sprintf(`{"id":"ctxpipe-mock","object":"chat.completion","created":%d,"model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`,
		time.Now().Unix(), model, text))
}

func openaiStream(model, text string) []string {
	var out []string
	chunk := func(delta, finish string) string {
		return fmt.Sprintf("data: {\"id\":\"ctxpipe-mock\",\"object\":\"chat.completion.chunk\",\"created\":%d,\"model\":%q,\"choices\":[{\"index\":0,\"delta\":%s,\"finish_reason\":%s}]}\n\n",
			time.Now().Unix(), model, delta, finish)
	}
	out = append(out, chunk(`{"role":"assistant","content":""}`, "null"))
	out = append(out, chunk(fmt.Sprintf(`{"content":%q}`, text), "null"))
	out = append(out, chunk(`{}`, `"stop"`))
	out = append(out, "data: [DONE]\n\n")
	return out
}

func anthropicJSON(model, text string) []byte {
	return []byte(fmt.Sprintf(`{"id":"msg_ctxpipe","type":"message","role":"assistant","model":%q,"content":[{"type":"text","text":%q}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":0,"output_tokens":0}}`,
		model, text))
}

func anthropicStream(model, text string) []string {
	var out []string
	ev := func(name, data string) string {
		return "event: " + name + "\ndata: " + data + "\n\n"
	}
	out = append(out, ev("message_start", fmt.Sprintf(`{"type":"message_start","message":{"id":"msg_ctxpipe","type":"message","role":"assistant","model":%q,"content":[],"stop_reason":null,"usage":{"input_tokens":0,"output_tokens":0}}}`, model)))
	out = append(out, ev("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`))
	out = append(out, ev("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}`, text)))
	out = append(out, ev("content_block_stop", `{"type":"content_block_stop","index":0}`))
	out = append(out, ev("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":0}}`))
	out = append(out, ev("message_stop", `{"type":"message_stop"}`))
	return out
}

// serveMockTool 返回 tool_call 响应，让宿主执行工具后把结果回传，实现多轮叠加。
func (p *pipe) serveMockTool(w http.ResponseWriter, rec capture) {
	fmt.Fprintf(os.Stderr, "[ctxpipe] serveMockTool round=%d tool=%s protocol=%s stream=%v\n", p.toolRound, p.mockTool, rec.Protocol, rec.Stream)
	toolName := p.mockTool
	toolArgs := fmt.Sprintf(`{"command":"echo round-%d"}`, p.toolRound)
	toolID := fmt.Sprintf("ctxpipe-tool-%d", p.toolRound)

	var body string
	switch rec.Protocol {
	case "anthropic":
		// Anthropic: content block with tool_use
		body = fmt.Sprintf(`{"id":"msg_ctxpipe","type":"message","role":"assistant","model":%q,"content":[{"type":"tool_use","id":%q,"name":%q,"input":{"command":%q}}],"stop_reason":"tool_use","stop_sequence":null,"usage":{"input_tokens":0,"output_tokens":0}}`,
			rec.Model, toolID, toolName, toolArgs)
	default:
		body = fmt.Sprintf(`{"id":"ctxpipe-mock","object":"chat.completion","created":%d,"model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":%q,"type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`,
			time.Now().Unix(), rec.Model, toolID, toolName, toolArgs)
	}
	if rec.Stream {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		flusher, _ := w.(http.Flusher)
		switch rec.Protocol {
		case "anthropic":
			for _, ev := range anthropicToolStream(rec.Model, toolID, toolName, toolArgs) {
				fmt.Fprint(w, ev)
			}
		default:
			for _, ev := range openaiToolStream(rec.Model, toolID, toolName, toolArgs) {
				fmt.Fprint(w, ev)
			}
		}
		if flusher != nil {
			flusher.Flush()
		}
	} else {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		w.Write([]byte(body))
	}
}

// openaiToolStream 生成 OpenAI SSE 分块，含 tool_calls delta。
// omp 用 stream:true 请求时必须走 SSE 分块格式，否则 tool_calls 会被丢掉。
func openaiToolStream(model, toolID, toolName, toolArgs string) []string {
	var out []string
	chunk := func(delta, finish string) string {
		return fmt.Sprintf("data: {\"id\":\"ctxpipe-mock\",\"object\":\"chat.completion.chunk\",\"created\":%d,\"model\":%q,\"choices\":[{\"index\":0,\"delta\":%s,\"finish_reason\":%s}]}\n\n",
			time.Now().Unix(), model, delta, finish)
	}
	out = append(out, chunk(`{"role":"assistant","content":null}`, "null"))
	out = append(out, chunk(fmt.Sprintf(`{"tool_calls":[{"index":0,"id":%q,"type":"function","function":{"name":%q,"arguments":%q}}]}`, toolID, toolName, toolArgs), "null"))
	out = append(out, chunk(`{}`, `"tool_calls"`))
	out = append(out, "data: [DONE]\n\n")
	return out
}

// anthropicToolStream 生成 Anthropic SSE 事件，含 tool_use content block。
func anthropicToolStream(model, toolID, toolName, toolArgs string) []string {
	var out []string
	ev := func(name, data string) string {
		return "event: " + name + "\ndata: " + data + "\n\n"
	}
	out = append(out, ev("message_start", fmt.Sprintf(`{"type":"message_start","message":{"id":"msg_ctxpipe","type":"message","role":"assistant","model":%q,"content":[],"stop_reason":null,"usage":{"input_tokens":0,"output_tokens":0}}}`, model)))
	out = append(out, ev("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":%q,"name":%q,"input":{}}}`, toolID, toolName)))
	out = append(out, ev("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%q}}`, toolArgs)))
	out = append(out, ev("content_block_stop", `{"type":"content_block_stop","index":0}`))
	out = append(out, ev("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":0}}`))
	out = append(out, ev("message_stop", `{"type":"message_stop"}`))
	return out
}

// flushWriter 保证 SSE 逐块吐给客户端，不被缓冲。
type flushWriter struct {
	w io.Writer
	f http.Flusher
}

func (fw *flushWriter) Write(b []byte) (int, error) {
	n, err := fw.w.Write(b)
	if fw.f != nil {
		fw.f.Flush()
	}
	return n, err
}
