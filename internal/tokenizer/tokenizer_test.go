package tokenizer

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

// TestEmbeddedVocabIntegrity 守住内嵌词表的完整性。
//
// 词表是从 OpenAI 公开地址取下来的原始文件（base64 编码的 token + rank）。
// 它的 sha256 必须与预期一致——否则说明文件被改过、被截断，
// 或者换成了别的东西，而那会静默改变所有 token 数。
func TestEmbeddedVocabIntegrity(t *testing.T) {
	const wantSHA = "223921b76ee99bde995b7ff738513eef100fb51d18c93597a113bcffe865b2a7"
	got := sha256.Sum256(cl100kVocab)
	if hex.EncodeToString(got[:]) != wantSHA {
		t.Fatalf("内嵌词表 sha256 = %s, want %s", hex.EncodeToString(got[:]), wantSHA)
	}
	if len(cl100kVocab) == 0 {
		t.Fatal("内嵌词表是空的")
	}
}

// TestCountIsNeverEstimated 守住「Count 不折算」这条硬约束。
//
// 旧版本在词表拿不到时退化成 len(s)/4+1 的字符估算，并把结果当 token 显示。
// 现在词表内嵌、加载失败即 panic——所以 Count 必须恒为精确。
func TestCountIsNeverEstimated(t *testing.T) {
	cases := []string{
		"hello world",
		"你好，世界！这是一个测试。",
		`{"type":"function","function":{"name":"bash"}}`,
		"混合 mixed 文本 with JSON {\"a\":1} 和中文",
	}
	for _, s := range cases {
		n, exact := Count(s)
		if !exact {
			t.Errorf("Count(%q) 返回非精确——Count 不得降级成字符估算", s)
		}
		if n <= 0 {
			t.Errorf("Count(%q) = %d, want > 0", s, n)
		}
		// 与字符÷4 的估算值不同——证明走的是真分词。
		if est := len(s)/4 + 1; n == est && len(s) > 8 {
			t.Errorf("Count(%q) = %d 与字符÷4 估算相同——疑似走了降级路径", s, n)
		}
	}
}

// TestCountIsDeterministic 守住「同一份词表在每台机器上结果一致」。
//
// 词表内嵌意味着不依赖网络、不依赖缓存目录、不依赖运行时下载。
// 连续调用必须给出同一个数。
func TestCountIsDeterministic(t *testing.T) {
	s := "上下文结构分析：system_prompt + tool_def + user"
	first, _ := Count(s)
	for i := range 100 {
		n, _ := Count(s)
		if n != first {
			t.Fatalf("第 %d 次 Count = %d, want %d（词表加载不确定）", i, n, first)
		}
	}
}

// TestEmptyString 边界：空串是 0 token，且精确。
func TestEmptyString(t *testing.T) {
	n, exact := Count("")
	if n != 0 {
		t.Errorf("Count(\"\") = %d, want 0", n)
	}
	if !exact {
		t.Error("Count(\"\") 返回非精确")
	}
}
