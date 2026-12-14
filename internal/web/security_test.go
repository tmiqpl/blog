package web

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmiqpl/blog/internal/proxy"
	"github.com/tmiqpl/blog/internal/setup"
	"github.com/tmiqpl/blog/internal/site"
	"github.com/tmiqpl/blog/internal/store"
)

func newTestServerWithProxy(t *testing.T, trusted string) *Server {
	t.Helper()

	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	proxyCfg, err := proxy.New(trusted)
	if err != nil {
		t.Fatalf("解析受信代理失败: %v", err)
	}

	srv, err := New(Options{
		Store:        st,
		Templates:    os.DirFS("../.."),
		Static:       os.DirFS("../.."),
		SiteDefaults: site.Info{Title: "默认标题"},
		State:        setup.NewState(false),
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		Proxy:        proxyCfg,
	})
	if err != nil {
		t.Fatalf("构造前台服务失败: %v", err)
	}
	return srv
}

func initCookieSecure(t *testing.T, srv *Server, remoteAddr string, headers map[string]string) bool {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, "/init", nil)
	req.RemoteAddr = remoteAddr
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	for _, c := range rec.Result().Cookies() {
		if c.Name == initCSRFCookie {
			return c.Secure
		}
	}
	t.Fatal("初始化页面应下发 CSRF Cookie")
	return false
}

func TestInitCookieSecureIgnoresSpoofedForwardedProto(t *testing.T) {
	srv := newTestServerWithProxy(t, "")

	if initCookieSecure(t, srv, "203.0.113.9:1234", map[string]string{"X-Forwarded-Proto": "https"}) {
		t.Error("未配置受信代理时不应采信客户端自带的 X-Forwarded-Proto")
	}
}

func TestInitCookieSecureFromTrustedProxy(t *testing.T) {
	srv := newTestServerWithProxy(t, "127.0.0.1")

	if !initCookieSecure(t, srv, "127.0.0.1:1234", map[string]string{"X-Forwarded-Proto": "https"}) {
		t.Error("受信代理声明 https 时应给 Cookie 加 Secure")
	}
}

func TestStaticDirectoryListingDisabled(t *testing.T) {
	srv, _ := newTestServer(t, true)

	if rec := do(srv, http.MethodGet, "/static/css/", nil, nil); rec.Code != http.StatusNotFound {
		t.Errorf("静态目录列表应返回 404，实际 %d", rec.Code)
	}
	if rec := do(srv, http.MethodGet, "/static/css/style.css", nil, nil); rec.Code != http.StatusOK {
		t.Errorf("具体静态文件应可访问，实际 %d", rec.Code)
	}
}

// assertNoInlineScript 检查页面里没有内联 <script>，
// 否则严格 CSP（script-src 'self'）会把它拦掉。
func assertNoInlineScript(t *testing.T, body string) {
	t.Helper()

	for i := 0; i < len(body); i++ {
		if !strings.HasPrefix(body[i:], "<script") {
			continue
		}
		end := strings.IndexByte(body[i:], '>')
		if end < 0 {
			t.Fatalf("页面中的 <script> 标签没有闭合")
		}
		if tag := body[i : i+end+1]; !strings.Contains(tag, "src=") {
			t.Errorf("页面含内联脚本，会被 CSP 拦截: %s", tag)
		}
	}
}

func TestPagesHaveNoInlineScript(t *testing.T) {
	initialized, _ := newTestServer(t, true)
	assertNoInlineScript(t, do(initialized, http.MethodGet, "/", nil, nil).Body.String())

	pending, _ := newTestServer(t, false)
	assertNoInlineScript(t, do(pending, http.MethodGet, "/init", nil, nil).Body.String())
}
