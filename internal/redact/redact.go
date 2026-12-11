// Package redact 打码请求体里的密钥形态字段。
//
// 字节级处理：只替换密钥字段的值，其余部分（键顺序、空白、嵌套结构）原样保留。
//
// 这一点很关键——录制下来的请求体要拿去分词。只要动了非密钥内容的字节，
// 分析器算出的 token 就对不上上游自记的 prompt_tokens，尺子就不准了。
package redact

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// secretKeys 是需要打码的字段名（小写比较）。
var secretKeys = map[string]bool{
	"api_key": true, "apikey": true, "key": true, "token": true,
	"access_token": true, "refresh_token": true, "password": true,
	"secret": true, "authorization": true, "auth": true,
}

// Keys 返回会被打码的字段名，供文档与测试引用。
func Keys() []string {
	out := make([]string, 0, len(secretKeys))
	for k := range secretKeys {
		out = append(out, k)
	}
	return out
}

// Body 打码请求体里的密钥字段，返回新的字节。
func Body(body []byte) []byte {
	return redactRaw(body)
}

func redactRaw(raw []byte) []byte {
	trimmed := bytes.TrimLeft(raw, " \t\r\n")
	if len(trimmed) == 0 {
		return raw
	}
	switch trimmed[0] {
	case '{':
		return redactObject(raw)
	case '[':
		return redactArray(raw)
	default:
		return raw
	}
}

func redactObject(raw []byte) []byte {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return raw
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return raw
	}

	var out bytes.Buffer
	out.WriteByte('{')
	first := true
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return raw
		}
		key, _ := keyTok.(string)
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return raw
		}
		if !first {
			out.WriteByte(',')
		}
		first = false
		kb, err := json.Marshal(key)
		if err != nil {
			return raw
		}
		out.Write(kb)
		out.WriteByte(':')
		if secretKeys[strings.ToLower(key)] {
			out.WriteString(placeholder(val))
		} else {
			out.Write(redactRaw(val))
		}
	}
	out.WriteByte('}')
	return out.Bytes()
}

func redactArray(raw []byte) []byte {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return raw
	}
	if d, ok := tok.(json.Delim); !ok || d != '[' {
		return raw
	}

	var out bytes.Buffer
	out.WriteByte('[')
	first := true
	for dec.More() {
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return raw
		}
		if !first {
			out.WriteByte(',')
		}
		first = false
		out.Write(redactRaw(val))
	}
	out.WriteByte(']')
	return out.Bytes()
}

// placeholder 生成占位符：字符串保留长度信息，非字符串统一替换。
func placeholder(val json.RawMessage) string {
	var s string
	if json.Unmarshal(val, &s) == nil {
		return fmt.Sprintf("%q", fmt.Sprintf("<redacted:%d>", len(s)))
	}
	return `"<redacted>"`
}
