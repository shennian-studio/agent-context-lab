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
	"bytes"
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

	"github.com/chentianxiong123/agent-context-lab/internal/provider"
	"github.com/chentianxiong123/agent-context-lab/internal/redact"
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
	provider  *provider.Provider
	mu        sync.Mutex
	seq       int
	mock      bool
	redact    bool
	maxResp   int
	recordHdr bool
}

func main() {
	listen := flag.String("listen", "127.0.0.1:8787", "监听地址")
	upstream := flag.String("upstream", "", "上游 base URL（不转发时可不填）")
	outDir := flag.String("out", "", "录制输出目录（不填则不落盘）")
	mock := flag.Bool("mock", false, "用 mock 供应商回复（OpenAI 兼容，usage 为真实 token）")
	mockText := flag.String("mock-text", "[ctxpipe] 收到", "mock 供应商的文本回复")
	mockModel := flag.String("mock-model", "ctxpipe-mock", "mock 供应商声明的模型名")
	mockTool := flag.String("mock-tool", "", "工具名（多轮叠加：每轮返回一个 tool_call，工具结果自动回传）")
	mockTurns := flag.Int("mock-turns", 3, "工具调用轮数（第 N 轮后停止，返回文本）")
	noRedact := flag.Bool("no-redact", false, "不脱敏请求体（危险，仅离线实验用）")
	flag.Parse()

	p := &pipe{
		mock:    *mock,
		redact:  !*noRedact,
		maxResp: 256 << 10,
		client:  &http.Client{Timeout: 10 * time.Minute},
	}

	// mock 模式：扮演真正的 OpenAI 兼容供应商。
	// usage 里的 token 用 cl100k_base 真实分词，不是硬编码的 0——
	// mock 要像真上游一样报数，录出来的 usage 才有对照价值。
	// 注意：这是 mock 自己的模拟值，不代表任何真实上游的分词口径。
	if *mock {
		p.provider = provider.New(provider.Options{
			ModelID:   *mockModel,
			Text:      *mockText,
			ToolName:  *mockTool,
			ToolTurns: *mockTurns,
			ToolArgs: func(round int) string {
				return fmt.Sprintf(`{"command":"echo round-%d"}`, round+1)
			},
		})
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

	protocol, model, stream, nMsg, nTools := inspect(r.URL.Path, body)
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
		recBody = redact.Body(body)
	}
	if json.Valid(recBody) {
		rec.Request = json.RawMessage(recBody)
	} else {
		rec.Request = json.RawMessage(fmt.Sprintf("%q", string(recBody)))
	}

	if p.mock {
		respBody, status := p.serveProvider(w, r, body)
		rec.Status = status
		rec.RespBytes = len(respBody)
		if json.Valid(respBody) {
			rec.Response = json.RawMessage(respBody)
		} else {
			rec.Response = json.RawMessage(fmt.Sprintf("%q", string(respBody)))
		}
		fmt.Fprintf(os.Stderr, "[ctxpipe] mock request model=%s msgs=%d status=%d\n", rec.Model, rec.Messages, rec.Status)
		p.write(rec)
		return
	}

	upReq, err := http.NewRequestWithContext(r.Context(), r.Method, p.target(r.URL), bytes.NewReader(body))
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

	resp, err := p.doUpstream(upReq)
	if err != nil {
		rec.Status = 502
		p.write(rec)
		// 不把 Go 错误串甩给宿主：那是给开发者看的，而且会打断宿主会话。
		// 细节写进本地日志，宿主只看到一个稳定的 502。
		log.Printf("ctxpipe upstream 失败: %v", err)
		http.Error(w, "upstream unavailable", http.StatusBadGateway)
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

// doUpstream 发上游请求，传输层失败重试一次。
//
// 重试只针对「根本没拿到响应」的情况（连接失败、超时）。
// 拿到 4xx/5xx 就直接返回——那是上游的答案，重试没有意义，
// 还会把上游的限流账打穿。
func (p *pipe) doUpstream(req *http.Request) (*http.Response, error) {
	resp, err := p.client.Do(req)
	if err == nil {
		return resp, nil
	}
	first := err

	// 重试需要重放 body：GetBody 由 http.NewRequestWithContext 对
	// bytes.Reader 自动设置，这里直接用它。
	if req.GetBody == nil {
		return nil, first
	}
	body, gerr := req.GetBody()
	if gerr != nil {
		return nil, first
	}
	retry := req.Clone(req.Context())
	retry.Body = body
	log.Printf("ctxpipe upstream 传输失败，重试一次: %v", first)
	return p.client.Do(retry)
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

// serveProvider 把请求交给 mock 供应商，并把响应体录下来。
//
// 响应体边转发边缓存——流式 SSE 也会完整落盘，这样 wire 分析器
// 能从响应里读到上游自记的 usage（精确 token）。
func (p *pipe) serveProvider(w http.ResponseWriter, r *http.Request, body []byte) ([]byte, int) {
	r2 := r.Clone(r.Context())
	r2.Body = io.NopCloser(bytes.NewReader(body))
	r2.ContentLength = int64(len(body))

	cw := &captureWriter{ResponseWriter: w, status: http.StatusOK}
	p.provider.ServeHTTP(cw, r2)
	return cw.body.Bytes(), cw.status
}

// captureWriter 透传响应给客户端，同时缓存一份用于录制。
type captureWriter struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (cw *captureWriter) WriteHeader(code int) {
	cw.status = code
	cw.ResponseWriter.WriteHeader(code)
}

func (cw *captureWriter) Write(b []byte) (int, error) {
	cw.body.Write(b)
	return cw.ResponseWriter.Write(b)
}

func (cw *captureWriter) Flush() {
	if f, ok := cw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// inspect 从请求体与路径推断协议、模型、消息数与工具数。
//
// 协议优先看路径——路径是最硬的证据：
// Anthropic 宿主打 /v1/messages，Responses 宿主打 /v1/responses。
// 只看 body 形状会漏判：Responses 的 body 里没有 messages 数组，
// Anthropic 的 body 里也没有 messages 的 OpenAI 特征。
func inspect(path string, body []byte) (protocol, model string, stream bool, nMsg, nTools int) {
	var m map[string]any
	if json.Unmarshal(body, &m) != nil {
		return protocolOfPath(path), "", false, 0, 0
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
	if arr, ok := m["input"].([]any); ok {
		nMsg = len(arr)
	}
	if arr, ok := m["tools"].([]any); ok {
		nTools = len(arr)
	}
	_, hasSystem := m["system"]
	_, hasMax := m["max_tokens"]
	_, hasInstructions := m["instructions"]

	// 路径优先——它是更硬的证据。
	// Anthropic 的 API 就是 /v1/messages，Responses 就是 /v1/responses：
	// 哪怕 body 里有 messages 数组（Anthropic 也有），也仍然是 Anthropic。
	protocol = protocolOfPath(path)
	if protocol == "unknown" {
		// 路径不认识，才看 body 形状。
		switch {
		case hasSystem && hasMax:
			protocol = "anthropic"
		case hasInstructions:
			protocol = "responses"
		case nMsg > 0:
			protocol = "openai"
		}
	}
	return
}

// protocolOfPath 按路径判协议。
//
// 路径是比 body 形状更硬的证据：有些宿主发的 body 里没有任何
// 能区分协议的特征（比如 Responses 的 input 是纯字符串）。
func protocolOfPath(path string) string {
	switch {
	case strings.HasSuffix(path, "/messages"), strings.HasSuffix(path, "/messages/count_tokens"):
		return "anthropic"
	case strings.HasSuffix(path, "/responses"):
		return "responses"
	case strings.HasSuffix(path, "/chat/completions"):
		return "openai"
	default:
		return "unknown"
	}
}

// 密钥形态字段打码：值不落盘，只留字段名与长度。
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
