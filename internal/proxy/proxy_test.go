package proxy

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
)

// tlsState 只用于标记「直连走了 TLS」。
var tlsState tls.ConnectionState

func mustConfig(t *testing.T, raw string) *Config {
	t.Helper()
	c, err := New(raw)
	if err != nil {
		t.Fatalf("解析受信代理失败: %v", err)
	}
	return c
}

func requestFrom(remoteAddr string, headers map[string]string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = remoteAddr
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req
}

func TestNewRejectsInvalidEntries(t *testing.T) {
	for _, raw := range []string{"not-an-ip", "10.0.0.0/33", "1.2.3.4/abc"} {
		if _, err := New(raw); err == nil {
			t.Errorf("New(%q) 应返回错误", raw)
		}
	}
}

func TestClientIPIgnoresForwardedForWhenUntrusted(t *testing.T) {
	c := mustConfig(t, "")
	req := requestFrom("203.0.113.9:5555", map[string]string{
		"X-Forwarded-For": "1.2.3.4",
	})

	if got := c.ClientIP(req); got != "203.0.113.9" {
		t.Errorf("ClientIP = %q，非受信来源应忽略 X-Forwarded-For", got)
	}
}

func TestClientIPUsesForwardedForFromTrustedProxy(t *testing.T) {
	c := mustConfig(t, "127.0.0.1, 10.0.0.0/8")
	req := requestFrom("127.0.0.1:5555", map[string]string{
		// 最右侧是最近一跳（受信代理），左边是客户端
		"X-Forwarded-For": "198.51.100.7, 10.1.2.3",
	})

	if got := c.ClientIP(req); got != "198.51.100.7" {
		t.Errorf("ClientIP = %q，期望 198.51.100.7", got)
	}
}

func TestClientIPSkipsMultipleTrustedHops(t *testing.T) {
	c := mustConfig(t, "127.0.0.1, 10.0.0.0/8")
	req := requestFrom("127.0.0.1:5555", map[string]string{
		"X-Forwarded-For": "198.51.100.7, 10.9.9.9, 10.1.2.3",
	})

	if got := c.ClientIP(req); got != "198.51.100.7" {
		t.Errorf("ClientIP = %q，期望 198.51.100.7", got)
	}
}

func TestClientIPFallsBackWhenForwardedForMissing(t *testing.T) {
	c := mustConfig(t, "127.0.0.1")
	req := requestFrom("127.0.0.1:5555", nil)

	if got := c.ClientIP(req); got != "127.0.0.1" {
		t.Errorf("ClientIP = %q，期望 127.0.0.1", got)
	}
}

func TestClientIPUnknownForUnparsableAddress(t *testing.T) {
	c := mustConfig(t, "")

	if got := c.ClientIP(requestFrom("not-an-address", nil)); got != "unknown" {
		t.Errorf("ClientIP = %q，期望 unknown", got)
	}
}

func TestIsHTTPS(t *testing.T) {
	trusted := mustConfig(t, "127.0.0.1")
	untrusted := mustConfig(t, "")

	if !trusted.IsHTTPS(requestFrom("127.0.0.1:1", map[string]string{"X-Forwarded-Proto": "https"})) {
		t.Error("受信代理声明 https 时应视为 HTTPS")
	}
	if untrusted.IsHTTPS(requestFrom("203.0.113.9:1", map[string]string{"X-Forwarded-Proto": "https"})) {
		t.Error("非受信来源的 X-Forwarded-Proto 不应被采信")
	}
	if trusted.IsHTTPS(requestFrom("127.0.0.1:1", map[string]string{"X-Forwarded-Proto": "http"})) {
		t.Error("声明 http 时不应视为 HTTPS")
	}

	req := requestFrom("127.0.0.1:1", nil)
	req.TLS = &tlsState
	if !untrusted.IsHTTPS(req) {
		t.Error("直连 TLS 应视为 HTTPS")
	}
}
