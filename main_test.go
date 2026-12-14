package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmiqpl/blog/internal/store"
)

// flushableRecorder 在 httptest.ResponseRecorder 基础上补一个 Flush，
// 用来探测 Flush 是否真的透传到了底层连接。
type flushableRecorder struct {
	*httptest.ResponseRecorder
	flushed bool
}

func (r *flushableRecorder) Flush() {
	r.flushed = true
	r.ResponseRecorder.Flush()
}

// TestLogRequestsForwardsFlush 验证日志中间件的 statusRecorder 不阻断 Flush：
// 内层处理器（如 MCP 的 SSE 流式响应）调用 http.ResponseController.Flush() 时，
// 底层连接必须收到 Flush，否则流式输出会被缓冲到响应结束才发出。
func TestVersionLineIncludesBuildDate(t *testing.T) {
	oldV, oldD := version, buildDate
	t.Cleanup(func() { version, buildDate = oldV, oldD })

	version, buildDate = "1.2.3", "2026-11-11T08:30:00Z"

	line := versionLine()
	if !strings.Contains(line, "2026-11-11") {
		t.Errorf("版本信息应包含编译日期，实际 %q", line)
	}
	if !strings.Contains(line, "1.2.3") {
		t.Errorf("版本信息应包含版本号，实际 %q", line)
	}
}

func TestLogRequestsForwardsFlush(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("Flush 不应返回错误: %v", err)
		}
	})

	rec := &flushableRecorder{ResponseRecorder: httptest.NewRecorder()}
	req := httptest.NewRequest(http.MethodGet, "/mcp", nil)

	logRequests(logger, inner).ServeHTTP(rec, req)

	if !rec.flushed {
		t.Error("内层处理器的 Flush 应透传到底层 ResponseWriter，实际没有到达")
	}
	if rec.Code != http.StatusOK {
		t.Errorf("状态码应为 200，实际 %d", rec.Code)
	}
}

// deadlineRecorder 记录 SetWriteDeadline 是否真的到达底层连接。
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
	called   bool
}

func (d *deadlineRecorder) SetWriteDeadline(t time.Time) error {
	d.deadline = t
	d.called = true
	return nil
}

// TestLogRequestsForwardsWriteDeadline 验证日志中间件不阻断 ResponseController：
// MCP 的 SSE 流需要放宽写超时，能力必须能穿透中间件到达底层连接。
func TestLogRequestsForwardsWriteDeadline(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).SetWriteDeadline(time.Time{}); err != nil {
			t.Errorf("SetWriteDeadline 不应返回错误: %v", err)
		}
	})

	rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	logRequests(logger, inner).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/mcp", nil))

	if !rec.called {
		t.Fatal("SetWriteDeadline 应透传到底层 ResponseWriter")
	}
	if !rec.deadline.IsZero() {
		t.Errorf("应清除写超时（零值），实际 %v", rec.deadline)
	}
}

func TestSecurityHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	csp := rec.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "script-src 'self'", "frame-ancestors 'none'", "object-src 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP 缺少 %q，实际 %q", want, csp)
		}
	}
	want := map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "same-origin",
	}
	for name, value := range want {
		if got := rec.Header().Get(name); got != value {
			t.Errorf("%s = %q，期望 %q", name, got, value)
		}
	}
}

func TestExportNameRejectsPathTraversal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(t.TempDir(), "db")
	st := transferDB(t, path)
	id, err := st.CreatePost(store.PostInput{Title: "旧文", Content: "正文"})
	if err != nil {
		t.Fatal(err)
	}
	legacySlug(t, path, id, "../old")
	if err := cmdExport([]string{"-db", path, dir}); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 || files[0].Name() != "post-1.md" {
		t.Fatalf("files=%v err=%v", files, err)
	}
}

func TestImportRejectsInvalidSlug(t *testing.T) {
	src := t.TempDir()
	md := filepath.Join(src, "bad.md")
	content := "---\ntitle: 恶意文件\nslug: ../../evil\n---\n\n正文\n"
	if err := os.WriteFile(md, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(t.TempDir(), "blog.db")
	err := cmdImport([]string{"-db", dbPath, src})
	if err == nil || !strings.Contains(err.Error(), "slug") {
		t.Fatalf("非法 slug 应让导入失败，实际 err = %v", err)
	}

	st, openErr := store.Open(dbPath)
	if openErr != nil {
		t.Fatal(openErr)
	}
	t.Cleanup(func() { _ = st.Close() })
	if n, _ := st.CountPosts(); n != 0 {
		t.Errorf("非法 slug 不应写入数据库，实际 %d 篇", n)
	}
}
