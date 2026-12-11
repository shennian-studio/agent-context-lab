package provider

import (
	"encoding/json"
	"net/http"
)

// OpenAI 的错误响应格式：
//
//	{"error": {"message": "...", "type": "...", "param": "...", "code": "..."}}
//
// type 取值与 HTTP 状态码的对应关系（OpenAI 官方约定）：
//
//	400 invalid_request_error
//	401 authentication_error
//	403 permission_error
//	404 not_found_error
//	422 unprocessable_entity
//	429 rate_limit_error
//	500 server_error / api_error
//	503 service_unavailable
type apiError struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Param   string `json:"param"`
	Code    string `json:"code"`
	// Status 覆盖默认的状态码推导。非 0 时优先。
	Status int `json:"-"`
}

type errorEnvelope struct {
	Error apiError `json:"error"`
}

// writeError 写出 OpenAI 格式的错误。
func writeError(w http.ResponseWriter, status int, message, typ, param, code string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(errorEnvelope{Error: apiError{
		Message: message,
		Type:    typ,
		Param:   param,
		Code:    code,
	}})
}

// 常用错误类型的快捷写法。

func badRequest(w http.ResponseWriter, message, param, code string) {
	writeError(w, http.StatusBadRequest, message, "invalid_request_error", param, code)
}

func notFound(w http.ResponseWriter, message, param, code string) {
	writeError(w, http.StatusNotFound, message, "invalid_request_error", param, code)
}

func unauthorized(w http.ResponseWriter, message string) {
	writeError(w, http.StatusUnauthorized, message, "invalid_request_error", "api_key", "invalid_api_key")
}

func rateLimited(w http.ResponseWriter, message string) {
	writeError(w, http.StatusTooManyRequests, message, "rate_limit_error", "", "rate_limit_exceeded")
}

func serverError(w http.ResponseWriter, message, code string) {
	writeError(w, http.StatusInternalServerError, message, "server_error", "", code)
}

// Anthropic 的错误响应格式：
//
//	{"type": "error", "error": {"type": "...", "message": "..."}, "request_id": "req_..."}
//
// Anthropic 的 error.type 取值与状态码：
//
//	400 invalid_request_error
//	401 authentication_error
//	403 permission_error
//	404 not_found_error
//	413 request_too_large
//	429 rate_limit_error
//	500 api_error
//	529 overloaded_error
type anthropicErrorEnvelope struct {
	Type      string             `json:"type"`
	Error     anthropicErrorBody `json:"error"`
	RequestID string             `json:"request_id,omitempty"`
}

type anthropicErrorBody struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

func writeAnthropicError(w http.ResponseWriter, status int, message, typ string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(anthropicErrorEnvelope{
		Type:      "error",
		Error:     anthropicErrorBody{Type: typ, Message: message},
		RequestID: "req_" + randomID(),
	})
}
