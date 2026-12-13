package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Options 是代理的配置。
type Options struct {
	// Upstream 是上游的 baseURL（如 https://api.openai.com）。
	// 空则代理只做分析，不转发。
	Upstream string
	// Registry 是协议登记册。空则用 DefaultRegistry。
	Registry *Registry
	// OnSummary 是每次分析完的回调——用来把构成记下来。
	OnSummary func(*ContextSummary)
	// Rewrite 为 true 时转发**SDK 往返序列化后的字节**；
	// 默认转发**原始字节**。
	//
	// 默认转发原始字节，因为往返会重排键、可能丢未知字段——
	// 那是改变请求，不是观测。只有做实验（改写请求）时才开。
	Rewrite bool
}

// Server 是中间代理。
type Server struct {
	opts      Options
	registry  *Registry
	client    *http.Client
	mu        sync.Mutex
	summaries []*ContextSummary
}

// NewServer 建一个代理。
func NewServer(opts Options) *Server {
	reg := opts.Registry
	if reg == nil {
		reg = DefaultRegistry()
	}
	return &Server{
		opts:     opts,
		registry: reg,
		client:   &http.Client{Timeout: 10 * time.Minute},
	}
}

// Summaries 返回已记录的分析结果。
func (s *Server) Summaries() []*ContextSummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*ContextSummary, len(s.summaries))
	copy(out, s.summaries)
	return out
}

// Handler 返回代理的 HTTP handler。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/__ctxlab/summaries", s.handleSummaries)
	mux.HandleFunc("/", s.handleProxy)
	return mux
}

// handleSummaries 列出已分析出的上下文构成。
func (s *Server) handleSummaries(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(s.Summaries())
}

// handleProxy 是代理的主路径：
//
//	进来 → 反序列化 → 分析 → 序列化 → 发上游
func (s *Server) handleProxy(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "读请求体失败", http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	protocol, ok := ProtocolOfPath(r.URL.Path)
	if !ok {
		// 不认识的路径：原样转发，不分析。
		// 代理不能因为「看不懂」就拦住流量。
		s.forward(w, r, body)
		return
	}

	// 反序列化：用协议官方 SDK。
	decoded, req, err := s.registry.RoundTrip(protocol, body)
	if err != nil {
		// 解析不了照样转发——宿主可能是对的，SDK 可能漏了新字段。
		// 拦住流量比转发出去更糟。
		s.forward(w, r, body)
		return
	}

	// 分析：这一轮上下文由什么组成。
	sum, err := Analyze(protocol, req)
	if err == nil && sum != nil {
		s.mu.Lock()
		s.summaries = append(s.summaries, sum)
		s.mu.Unlock()
		if s.opts.OnSummary != nil {
			s.opts.OnSummary(sum)
		}
	}

	// 序列化 → 发上游。
	out := body
	if s.opts.Rewrite {
		out = decoded
	}
	s.forward(w, r, out)
}

// forward 把请求转发到上游，并把响应原样送回。
//
// 逐字节转发：不改请求，不改响应。代理是透明的。
func (s *Server) forward(w http.ResponseWriter, r *http.Request, body []byte) {
	if s.opts.Upstream == "" {
		// 没有上游：只分析不转发。返回概要让调用方看到结果。
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":   true,
			"note": "未配置上游：只分析不转发",
		})
		return
	}

	target, err := url.Parse(s.opts.Upstream)
	if err != nil {
		http.Error(w, "上游地址无效", http.StatusBadGateway)
		return
	}
	target.Path = strings.TrimRight(target.Path, "/") + r.URL.Path
	if r.URL.RawQuery != "" {
		target.RawQuery = r.URL.RawQuery
	}

	req, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), bytes.NewReader(body))
	if err != nil {
		http.Error(w, "构造上游请求失败", http.StatusBadGateway)
		return
	}
	// 请求头原样带过去（去掉 hop-by-hop 的）。
	copyHeaders(req.Header, r.Header)
	req.Header.Del("Connection")
	req.Header.Del("Proxy-Connection")
	req.Header.Del("Keep-Alive")
	req.Header.Del("Proxy-Authenticate")
	req.Header.Del("Proxy-Authorization")
	req.Header.Del("TE")
	req.Header.Del("Trailer")
	req.Header.Del("Transfer-Encoding")
	req.Header.Del("Upgrade")

	resp, err := s.client.Do(req)
	if err != nil {
		http.Error(w, "转发上游失败: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	copyHeaders(w.Header(), resp.Header)
	for _, h := range []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "TE", "Trailer", "Transfer-Encoding", "Upgrade"} {
		w.Header().Del(h)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// copyHeaders 复制 header。
func copyHeaders(dst, src http.Header) {
	for k, vs := range src {
		for _, v := range vs {
			dst.Add(k, v)
		}
	}
}

// DumpRequest 打印一次请求的原始字节——调试用。
func DumpRequest(body []byte) string {
	return fmt.Sprintf("%d 字节", len(body))
}

// ReverseProxy 是标准库的反向代理——需要更完整的转发语义时用它。
//
// 目前不用：标准库的反向代理会自己处理 body 转发，
// 但我们需要在中途读 body 做分析。
var _ = httputil.NewSingleHostReverseProxy
