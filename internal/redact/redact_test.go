package redact

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestBodyRedactsSecretValues(t *testing.T) {
	body := []byte(`{"model":"probe","api_key":"sk-secret-value","messages":[{"role":"user","content":"hello"}]}`)
	out := Body(body)

	if bytes.Contains(out, []byte("sk-secret-value")) {
		t.Fatalf("secret leaked: %s", out)
	}
	if !bytes.Contains(out, []byte("hello")) {
		t.Errorf("non-secret content must survive: %s", out)
	}
	if !bytes.Contains(out, []byte("<redacted:")) {
		t.Errorf("placeholder must record original length: %s", out)
	}
}

// TestBodyPreservesNonSecretBytes 锁定核心性质：
// 非密钥内容的字节必须原样保留，包括键顺序。
//
// 请求体要拿去分词；一旦重排键或改写空白，算出的 token 就偏离上游真值。
func TestBodyPreservesNonSecretBytes(t *testing.T) {
	body := []byte(`{"zeta":1,"alpha":{"nested":"keep"},"middle":[1,2,{"x":"y"}],"api_key":"secret"}`)
	out := Body(body)

	// 键顺序不变
	if bytes.Index(out, []byte(`"zeta"`)) > bytes.Index(out, []byte(`"alpha"`)) {
		t.Errorf("key order must be preserved: %s", out)
	}
	if bytes.Index(out, []byte(`"alpha"`)) > bytes.Index(out, []byte(`"middle"`)) {
		t.Errorf("key order must be preserved: %s", out)
	}
	// 非密钥内容原样
	for _, want := range []string{`"nested":"keep"`, `[1,2,{"x":"y"}]`} {
		if !bytes.Contains(out, []byte(want)) {
			t.Errorf("expected %s in %s", want, out)
		}
	}
}

// TestBodyRedactsNestedSecrets 密钥藏在嵌套结构里也要被打码。
func TestBodyRedactsNestedSecrets(t *testing.T) {
	body := []byte(`{"a":{"b":[{"password":"hunter2"},{"token":"abc"}]}}`)
	out := Body(body)

	if bytes.Contains(out, []byte("hunter2")) || bytes.Contains(out, []byte(`"abc"`)) {
		t.Fatalf("nested secret leaked: %s", out)
	}
}

// TestBodyStillValidJSON 打码后必须是合法 JSON。
func TestBodyStillValidJSON(t *testing.T) {
	body := []byte(`{"api_key":"k","nested":{"secret":"s","keep":1},"arr":[{"token":"t"}]}`)
	out := Body(body)

	var v any
	if err := json.Unmarshal(out, &v); err != nil {
		t.Fatalf("redacted body must be valid JSON: %v\n%s", err, out)
	}
}
