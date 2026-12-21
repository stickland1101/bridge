package auth

import (
	"testing"
	"time"
)

func TestSignVerifyRoundTrip(t *testing.T) {
	tok := "0123456789abcdef0123456789abcdef"
	now := time.Unix(1700000000, 0)
	ts := "1700000000"
	nonce := "00112233445566778899aabbccddeeff"
	sig := Sign(tok, ts, nonce, "POST", "/v1/exec", "", "abc")
	if err := Verify(tok, ts, nonce, "POST", "/v1/exec", "", "abc", sig, now); err != nil {
		t.Fatalf("合法签名被拒: %v", err)
	}
}

func TestVerifyRejectsTamper(t *testing.T) {
	tok := "0123456789abcdef0123456789abcdef"
	now := time.Unix(1700000000, 0)
	ts := "1700000000"
	nonce := "00112233445566778899aabbccddeeff"
	sig := Sign(tok, ts, nonce, "POST", "/v1/exec", "path=%2Fwork", "abc")

	cases := []struct{ name, method, path, query, body string }{
		{"改方法", "GET", "/v1/exec", "path=%2Fwork", "abc"},
		{"改路径", "POST", "/v1/session", "path=%2Fwork", "abc"},
		{"改body", "POST", "/v1/exec", "path=%2Fwork", "abd"},
		{"改query", "POST", "/v1/exec", "path=%2Fetc", "abc"},
	}
	for _, c := range cases {
		if err := Verify(tok, ts, nonce, c.method, c.path, c.query, c.body, sig, now); err == nil {
			t.Fatalf("%s 应被拒绝", c.name)
		}
	}
	if err := Verify("other-token-xxxxxxxxxxxxxxxxx", ts, nonce, "POST", "/v1/exec", "path=%2Fwork", "abc", sig, now); err == nil {
		t.Fatal("错误 token 应被拒绝")
	}
	if err := Verify(tok, ts, nonce, "POST", "/v1/exec", "path=%2Fwork", "abc", sig, now); err != nil {
		t.Fatalf("原签名应仍然有效: %v", err)
	}
}

// query 是执行内容（argv/cwd/dest）的载体，必须参与签名；
// 规范化后键序与转义差异不应导致失配。
func TestQueryCanonicalization(t *testing.T) {
	tok := "0123456789abcdef0123456789abcdef"
	now := time.Unix(1700000000, 0)
	ts := "1700000000"
	nonce := "00112233445566778899aabbccddeeff"
	sig := Sign(tok, ts, nonce, "GET", "/v1/session", "arg=b&arg=a&cwd=%2Fwork", "")

	// 同样的参数、不同的键序/转义写法，规范化后一致。
	same := Verify(tok, ts, nonce, "GET", "/v1/session", "cwd=/work&arg=b&arg=a", "", sig, now)
	if same != nil {
		t.Fatalf("等价 query 应通过: %v", same)
	}
	if err := Verify(tok, ts, nonce, "GET", "/v1/session", "cwd=/work&arg=a&arg=b", "", sig, now); err == nil {
		t.Fatal("argv 顺序被改写应被拒绝")
	}
}

func TestVerifyRejectsExpiredTimestamp(t *testing.T) {
	tok := "0123456789abcdef0123456789abcdef"
	ts := "1700000000"
	nonce := "00112233445566778899aabbccddeeff"
	sig := Sign(tok, ts, nonce, "GET", "/v1/health", "", "")
	// 超出 300 秒窗口即为过期
	late := time.Unix(1700000000+301, 0)
	if err := Verify(tok, ts, nonce, "GET", "/v1/health", "", "", sig, late); err != ErrSkew {
		t.Fatalf("过期时间戳应返回 ErrSkew, got %v", err)
	}
}

func TestEmptyTokenRejected(t *testing.T) {
	if err := Verify("", "1", "n", "GET", "/", "", "", "x", time.Now()); err != ErrNoToken {
		t.Fatalf("空 token 应被拒绝, got %v", err)
	}
}

func TestMissingNonceRejected(t *testing.T) {
	tok := "0123456789abcdef0123456789abcdef"
	ts := "1700000000"
	sig := Sign(tok, ts, "", "GET", "/v1/health", "", "")
	if err := Verify(tok, ts, "", "GET", "/v1/health", "", "", sig, time.Unix(1700000000, 0)); err != ErrNoNonce {
		t.Fatalf("空 nonce 应被拒绝, got %v", err)
	}
}

// 同一 nonce 在时间窗内只能通过一次：时间戳窗口只限制签名年龄，不阻止重放。
func TestReplayCacheRejectsDuplicateNonce(t *testing.T) {
	c := NewReplayCache()
	now := time.Unix(1700000000, 0)
	if !c.Accept("n1", now) {
		t.Fatal("首次 nonce 应被接受")
	}
	if c.Accept("n1", now) {
		t.Fatal("重复 nonce 应被拒绝")
	}
	if !c.Accept("n2", now) {
		t.Fatal("不同 nonce 应被接受")
	}
	// 窗口过后同一 nonce 可以再用（旧签名此时已被时间窗拒绝，无实际风险）。
	if !c.Accept("n1", now.Add(MaxSkew+time.Second)) {
		t.Fatal("过期后的 nonce 应被回收")
	}
}

// 重放缓存必须有空间上界：合法密钥持有者灌 nonce 不能把执行端内存吃光。
func TestReplayCacheBounded(t *testing.T) {
	old := maxReplayEntries
	maxReplayEntries = 2
	defer func() { maxReplayEntries = old }()

	c := NewReplayCache()
	now := time.Unix(1700000000, 0)
	if !c.Accept("a", now) || !c.Accept("b", now) {
		t.Fatal("前两个 nonce 应被接受")
	}
	if c.Accept("c", now) {
		t.Fatal("缓存满时应拒绝新 nonce（fail-closed）")
	}
	if len(c.seen) != 2 {
		t.Fatalf("缓存突破上限: %d", len(c.seen))
	}
	// 过期后仍应能重新接受，不是永久卡死。
	later := now.Add(MaxSkew + time.Second)
	if !c.Accept("c", later) {
		t.Fatal("过期清扫后应恢复接受")
	}
}
