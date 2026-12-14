// Command blog 启动一个基于 Go 标准库 + SQLite 的个人博客站点。
//
// 用法：
//
//	blog serve  [-addr :18080] [-db data/blog.db] [-about content/about.md] [-compress 5KB] [-dev]
//	blog import [-db data/blog.db] [-draft] [目录]     # 从 Markdown 文件导入文章
//	blog export [-db data/blog.db] [目录]              # 把文章导出为 Markdown 文件
package main

import (
	"context"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/tmiqpl/blog/internal/admin"
	"github.com/tmiqpl/blog/internal/auth"
	"github.com/tmiqpl/blog/internal/captcha"
	"github.com/tmiqpl/blog/internal/compress"
	"github.com/tmiqpl/blog/internal/content"
	"github.com/tmiqpl/blog/internal/mcp"
	"github.com/tmiqpl/blog/internal/proxy"
	"github.com/tmiqpl/blog/internal/setup"
	"github.com/tmiqpl/blog/internal/store"
	"github.com/tmiqpl/blog/internal/web"
)

// 模板与静态资源编译进二进制，单文件即可部署。
// 若运行目录下存在同名文件夹，则优先使用磁盘版本，方便随时改样式。
//
//go:embed all:templates
var embeddedTemplates embed.FS

//go:embed all:static
var embeddedStatic embed.FS

const defaultDBPath = "data/blog.db"

// version 由构建时通过 -ldflags "-X main.version=..." 注入。
// 源码直接运行时保持 dev，便于区分「自己编译的」和「正式发布的」。
var version = "dev"

// buildDate 是编译时间（UTC），同样由构建时通过
// -ldflags "-X main.buildDate=..." 注入；源码直接运行时显示 unknown。
var buildDate = "unknown"

// versionLine 输出一行可复制的版本信息，方便部署后核对二进制。
func versionLine() string {
	return fmt.Sprintf("blog %s (%s/%s, %s, built %s)",
		version, runtime.GOOS, runtime.GOARCH, runtime.Version(), buildDate)
}

func main() {
	if err := dispatch(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
}

func dispatch(args []string) error {
	if len(args) == 0 {
		return cmdServe(nil)
	}

	switch args[0] {
	case "serve":
		return cmdServe(args[1:])
	case "import":
		return cmdImport(args[1:])
	case "export":
		return cmdExport(args[1:])
	case "help", "-h", "--help":
		usage()
		return nil
	case "version", "-version", "--version", "-v":
		fmt.Println(versionLine())
		return nil
	default:
		// 兼容 `blog -addr :9000` 这类直接传服务参数的用法
		return cmdServe(args)
	}
}

func usage() {
	fmt.Print(`个人博客系统

用法:
  blog serve  [-addr :18080] [-db data/blog.db] [-about content/about.md]
              [-admin-user admin] [-captcha slider|image|off] [-compress 5KB|off]
              [-trusted-proxies 127.0.0.1] [-dev]
  blog import [-db data/blog.db] [-draft] [目录]
  blog export [-db data/blog.db] [目录]
  blog version

说明:
  serve   启动 HTTP 服务（默认命令），前台在 /，管理后台在 /admin
  import  从 Markdown 批量导入（默认 posts）；显式 slug 可更新，自动别名冲突整批取消
  export  导出到新目录或空目录（默认 posts-export），文件名为 post-<ID>.md
  version 打印版本与构建目标平台
  help    查看本帮助（-h / --help 等效，各子命令也支持 -h）

MCP 接入:
  serve 同时在同一端口暴露 /mcp（Model Context Protocol，Streamable HTTP），
  让 AI 客户端能够读取、新增与编辑文章。是否启用由后台「MCP 接入」页面控制：
  未生成访问令牌时 /mcp 返回 404，生成后需在请求头带 Authorization: Bearer <令牌>。

  -captcha 控制后台登录的人机校验方式，默认 slider：
    slider  拖动滑块完成拼图（默认）
    image   输入图形字符验证码
    off     关闭（仅建议在内网或本地开发时使用）

  -compress 控制响应压缩，一个参数同时管开关与阈值，默认 5KB：
    5KB / 10240 / 1MB   响应体超过该阈值才压缩，单位按 1024 进制
    off                 关闭压缩（也可写 none / false / 0）
    on                  开启压缩并使用默认阈值
  阈值越大压得越少，压得太小的响应反而更大、更费 CPU。

  -trusted-proxies 指定受信反向代理的地址（如 127.0.0.1 或 10.0.0.0/8）。
  只有来自这些地址的请求才会采信 X-Forwarded-For / X-Forwarded-Proto，
  用于还原真实客户端 IP（登录限流）与 HTTPS 标记（Cookie Secure）。

首次启动:
  数据库为空时站点处于「未初始化」状态，访问任何页面都会引导到 /init。
  在那里填好站点信息与管理员账号后即完成初始化，/init 随即对外关闭。
  -admin-user 只用于预填初始化表单里的用户名，管理员密码在初始化页面设置。

环境变量:
  BLOG_ADDR / BLOG_DB / BLOG_ABOUT
  BLOG_ADMIN_USER / BLOG_CAPTCHA / BLOG_COMPRESS / BLOG_TRUSTED_PROXIES
  BLOG_TITLE / BLOG_AUTHOR / BLOG_DESCRIPTION / BLOG_BIO
  BLOG_GITHUB / BLOG_EMAIL / BLOG_ICP
`)
}

/* ------------------------------- serve ------------------------------- */

func cmdServe(args []string) error {
	flags := flag.NewFlagSet("serve", flag.ExitOnError)
	// 让 `blog serve -h/--help` 打印项目自己的帮助文本，
	// 而不是 flag 包自动生成的那份（两者容易不一致）
	flags.Usage = usage
	addr := flags.String("addr", env("BLOG_ADDR", ":18080"), "HTTP 监听地址")
	dbPath := flags.String("db", env("BLOG_DB", defaultDBPath), "SQLite 数据库文件路径")
	aboutPath := flags.String("about", env("BLOG_ABOUT", "content/about.md"), "关于页 Markdown 文件路径")
	adminUser := flags.String("admin-user", env("BLOG_ADMIN_USER", "admin"), "初始化页面预填的管理员用户名")
	captchaMode := flags.String("captcha", env("BLOG_CAPTCHA", admin.CaptchaModeSlider),
		"后台登录人机校验方式：slider（滑块拼图）| image（字符验证码）| off（关闭）")
	compressArg := flags.String("compress", env("BLOG_COMPRESS", "5KB"),
		"响应压缩：阈值（5KB / 10240 / 1MB）或 off（关闭）")
	trustedProxies := flags.String("trusted-proxies", env("BLOG_TRUSTED_PROXIES", ""),
		"受信反向代理的 IP / CIDR 列表（逗号分隔）；为空表示不信任任何代理")
	dev := flags.Bool("dev", false, "开发模式：禁用静态资源缓存")
	_ = flags.Parse(args)

	logger := newLogger()
	slog.SetDefault(logger)

	compressSpec, err := compress.ParseSpec(*compressArg)
	if err != nil {
		return fmt.Errorf("解析 -compress 参数失败: %w", err)
	}

	proxyCfg, err := proxy.New(*trustedProxies)
	if err != nil {
		return fmt.Errorf("解析 -trusted-proxies 参数失败: %w", err)
	}

	db, err := store.Open(*dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	logger.Info("数据库就绪", "path", *dbPath)

	// 站点是否已完成初始化。未完成时前台与后台都会把访客引导到 /init，
	// 因此这里不再自动写入站点设置或创建管理员账号。
	initialized, err := db.IsInitialized()
	if err != nil {
		return fmt.Errorf("读取初始化状态失败: %w", err)
	}
	state := setup.NewState(initialized)
	if !initialized {
		logger.Warn("站点尚未初始化，请访问初始化页面完成设置",
			"url", "http://localhost"+normalizeAddr(*addr)+setup.InitPath)
	}

	templates := pickFS("templates", embeddedTemplates)
	staticAssets := pickFS("static", embeddedStatic)

	// 前台站点
	siteSrv, err := web.New(web.Options{
		Store:            db,
		Templates:        templates,
		Static:           staticAssets,
		AboutPath:        *aboutPath,
		Dev:              *dev,
		Logger:           logger,
		SiteDefaults:     siteInfo(),
		State:            state,
		DefaultAdminUser: *adminUser,
		Proxy:            proxyCfg,
	})
	if err != nil {
		return err
	}

	// 管理后台
	sessions := auth.NewManager(7 * 24 * time.Hour)

	// 人机校验：按模式创建对应的管理器，关闭时不创建
	mode := normalizeCaptchaMode(*captchaMode)
	var (
		captchaMgr *captcha.Manager
		sliderMgr  *captcha.SliderManager
	)
	switch mode {
	case admin.CaptchaModeImage:
		captchaMgr = captcha.NewManager(5*time.Minute, captcha.DefaultOptions())
	case admin.CaptchaModeSlider:
		sliderMgr = captcha.NewSliderManager(5*time.Minute, 3*time.Minute, captcha.DefaultSliderOptions())
	}

	adminSrv, err := admin.New(admin.Options{
		Store:        db,
		Auth:         sessions,
		Captcha:      captchaMgr,
		Slider:       sliderMgr,
		Templates:    templates,
		Static:       staticAssets,
		SiteDefaults: siteInfo(),
		State:        state,
		Logger:       logger,
		Dev:          *dev,
		Proxy:        proxyCfg,
	})
	if err != nil {
		return err
	}

	// MCP 服务：让 AI 客户端通过 /mcp 读取与编辑文章。
	// 与前面几个服务共用同一个数据库连接，因此 MCP 写入后前台立即可见。
	mcpSrv, err := mcp.NewServer(mcp.Options{Store: db, Version: version})
	if err != nil {
		return err
	}

	// 统一入口：/admin 交给后台，/mcp 交给 MCP 服务，其余交给前台
	root := http.NewServeMux()
	root.Handle("/admin", adminSrv.Handler())
	root.Handle("/admin/", adminSrv.Handler())
	// MCP 的 Streamable HTTP 会建立长连接的 SSE 流，
	// 不能被服务器的全局 WriteTimeout（30s）提前掐断。
	root.Handle("/mcp", allowStreamingWrites(mcpSrv.Handler()))
	root.Handle("/", siteSrv.Handler())

	// 压缩放在日志内层：日志里的 bytes 就是实际发出的字节数，
	// 便于直观看出压缩带来的收益。关闭压缩时这一层直接透传，没有额外开销。
	compressed := compressSpec.Middleware(root)

	httpServer := &http.Server{
		Addr:              *addr,
		Handler:           securityHeaders(logRequests(logger, compressed)),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 定期清理过期会话
	gcDone := make(chan struct{})
	defer close(gcDone)
	go func() {
		ticker := time.NewTicker(30 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				adminSrv.GC()
			case <-gcDone:
				return
			}
		}
	}()

	errCh := make(chan error, 1)
	go func() {
		logger.Info("服务已启动",
			"url", "http://localhost"+normalizeAddr(*addr),
			"admin", "http://localhost"+normalizeAddr(*addr)+"/admin",
			"captcha", displayCaptchaMode(mode),
			"compress", compressSpec.String())
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		logger.Info("收到退出信号，正在关闭服务…")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("关闭服务失败: %w", err)
	}
	logger.Info("服务已关闭")
	return nil
}

/* ------------------------------ import ------------------------------ */

func cmdImport(args []string) error {
	flags := flag.NewFlagSet("import", flag.ExitOnError)
	flags.Usage = usage
	dbPath := flags.String("db", env("BLOG_DB", defaultDBPath), "SQLite 数据库文件路径")
	asDraft := flags.Bool("draft", false, "全部以草稿形式导入（站点上不显示）")
	_ = flags.Parse(args)

	dir := flags.Arg(0)
	if dir == "" {
		dir = "posts"
	}

	files, err := markdownFiles(dir)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("目录 %s 中没有找到 .md 文件", dir)
	}

	db, err := store.Open(*dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	var inputs []store.PostInput
	var paths []string
	for _, path := range files {
		raw, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("读取 %s 失败: %w", path, err)
		}

		source := string(raw)
		fm, body, err := content.Parse(source)
		if err != nil {
			return fmt.Errorf("解析 %s 失败: %w", path, err)
		}
		if strings.TrimSpace(body) == "" && !content.IsExport(source) {
			fmt.Printf("  跳过 %s：正文为空\n", filepath.Base(path))
			continue
		}

		title := fm.Title
		if title == "" {
			title = fallbackTitle(body, path)
		}
		slug := fm.Slug
		if slug != "" && !store.ValidSlug(slug) {
			return fmt.Errorf("解析 %s 失败: slug %q 不合法，只能包含中文、字母、数字、连字符和下划线", path, slug)
		}

		paths = append(paths, path)
		inputs = append(inputs, store.PostInput{
			Title:     title,
			Slug:      slug,
			Summary:   fm.Summary,
			Content:   body,
			Published: !fm.Draft && !*asDraft,
			CreatedAt: fm.Date,
			Tags:      fm.Tags,
		})
	}
	results, err := db.ImportPosts(inputs)
	if err != nil {
		var failed *store.ImportError
		if errors.As(err, &failed) {
			path := paths[failed.Index]
			if failed.Previous >= 0 {
				path += " 与 " + paths[failed.Previous]
			}
			return fmt.Errorf("导入 %s 失败: %w", path, err)
		}
		return fmt.Errorf("导入失败: %w", err)
	}
	var created, updated int
	for i, isNew := range results {
		title, slug := inputs[i].Title, inputs[i].Slug
		if slug == "" {
			slug = store.GenerateSlug(title)
		}
		action := "更新"
		if isNew {
			action = "新增"
			created++
		} else {
			updated++
		}
		fmt.Printf("  %s %-28s → /post/%s\n", action, title, slug)
	}

	fmt.Printf("\n完成：新增 %d 篇，更新 %d 篇。\n", created, updated)
	return nil
}

// markdownFiles 递归收集目录下的 Markdown 文件，忽略下划线开头的文件。
func markdownFiles(dir string) ([]string, error) {
	var files []string

	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != dir && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".") {
			return nil
		}
		if ext := strings.ToLower(filepath.Ext(name)); ext == ".md" || ext == ".markdown" {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("扫描目录 %s 失败: %w", dir, err)
	}

	sort.Strings(files)
	return files, nil
}

// fallbackTitle 在文件缺少 title 时，取正文的第一个一级标题或文件名。
func fallbackTitle(body, path string) string {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "# ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "# "))
		}
	}
	name := filepath.Base(path)
	return strings.TrimSuffix(name, filepath.Ext(name))
}

/* ------------------------------ export ------------------------------ */

func cmdExport(args []string) error {
	flags := flag.NewFlagSet("export", flag.ExitOnError)
	flags.Usage = usage
	dbPath := flags.String("db", env("BLOG_DB", defaultDBPath), "SQLite 数据库文件路径")
	_ = flags.Parse(args)

	dir := flags.Arg(0)
	if dir == "" {
		dir = "posts-export"
	}

	db, err := store.Open(*dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	posts, err := db.AllPosts()
	if err != nil {
		return err
	}
	if len(posts) == 0 {
		fmt.Println("数据库中没有文章可导出。")
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("导出目录 %s 非空，请指定空目录以免混入或覆盖旧备份", dir)
	}
	// 先检查所有历史别名映射，避免导出相互覆盖的文章。
	seen := make(map[string]int64, len(posts))
	for _, p := range posts {
		if !store.ValidSlug(p.Slug) {
			slug := store.SanitizeSlug(p.Slug)
			if slug == "" {
				slug = store.GenerateSlug(p.Title)
			}
			if slug == "" {
				return fmt.Errorf("文章 %d 无法生成合法别名，请先手动指定 slug", p.ID)
			}
			fmt.Printf("  文章 %d 的历史别名仅在导出副本中调整：%q → %q\n", p.ID, p.Slug, slug)
			p.Slug = slug
		}
		if other, ok := seen[p.Slug]; ok {
			return fmt.Errorf("文章 %d 与 %d 的导出别名 %q 冲突，请手动指定不同的 slug", other, p.ID, p.Slug)
		}
		seen[p.Slug] = p.ID
	}
	for _, p := range posts {
		names := make([]string, 0, len(p.Tags))
		for _, t := range p.Tags {
			names = append(names, t.Name)
		}

		raw, err := content.Format(content.FrontMatter{
			Title: p.Title, Slug: p.Slug, Date: p.CreatedAt,
			Tags: names, Summary: p.Summary, Draft: !p.Published,
		}, p.Content)
		if err != nil {
			return fmt.Errorf("导出文章 %d: %w", p.ID, err)
		}
		path := filepath.Join(dir, exportFileName(p.ID))
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, writeErr := file.WriteString(raw)
		if err := errors.Join(writeErr, file.Close()); err != nil {
			return fmt.Errorf("写入 %s 失败: %w", path, err)
		}
		fmt.Printf("  导出 %s\n", path)
	}

	fmt.Printf("\n完成：共导出 %d 篇到 %s/\n", len(posts), dir)
	return nil
}

/* ------------------------------ 辅助 ------------------------------ */

// pickFS 优先使用磁盘目录，不存在时回退到编译进二进制的版本。
func pickFS(dir string, embedded embed.FS) fs.FS {
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		return os.DirFS(".")
	}
	return embedded
}

func newLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
}

// logRequests 记录每个请求的方法、路径、状态码与耗时。
func logRequests(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)

		level := slog.LevelInfo
		if rec.status >= 500 {
			level = slog.LevelError
		} else if rec.status >= 400 {
			level = slog.LevelWarn
		}
		logger.Log(r.Context(), level, "request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"bytes", rec.bytes,
			"duration", time.Since(start).Round(time.Millisecond).String(),
		)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	n, err := r.ResponseWriter.Write(b)
	r.bytes += n
	return n, err
}

// Flush 把透传到底层连接。日志中间件包装了全部 handler（含 /mcp），
// 不透传 Flush 会阻断流式响应（如 MCP SSE）：内层的
// http.ResponseController.Flush() 会在这一层新掉。
func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap 让 http.ResponseController 能穿过这层包装，
// 从而使用 SetWriteDeadline 等底层能力（MCP 的 SSE 流需要）。
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// 文件名仅依赖数据库 ID，不受别名大小写、长度及文件系统限制影响。
func exportFileName(id int64) string { return fmt.Sprintf("post-%d.md", id) }

// securityHeaders 统一添加安全响应头。
//
// CSP 是这里最关键的一条：文章正文允许内嵌原始 HTML（goldmark 的 WithUnsafe），
// 没有 CSP 时一段 <script> 就是持久化 XSS；限制 script-src 为 'self' 后，
// 内联脚本与内联事件处理器都会被浏览器拦下，只允许加载本站的 JS 文件。
// 样式仍允许内联（模板与 Markdown 里都有 style 属性）。
const contentSecurityPolicy = "default-src 'self'; " +
	"base-uri 'none'; " +
	"object-src 'none'; " +
	"frame-ancestors 'none'; " +
	"form-action 'self'; " +
	"script-src 'self'; " +
	"style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data: https:; " +
	"font-src 'self' data:; " +
	"connect-src 'self'; " +
	"media-src 'self' https:"

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// allowStreamingWrites 清除写超时，供 SSE 这类长连接使用。
// 全局 WriteTimeout 对普通请求是必要的保护，但会掐断 MCP 的流式响应。
func allowStreamingWrites(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 失败也不阻断请求：某些包装类型不支持设置超时，此时退回全局设置。
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
		next.ServeHTTP(w, r)
	})
}

func env(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// normalizeCaptchaMode 把命令行与环境变量的取值归一化为三种模式之一。
// 兼容早期把 -captcha 当布尔开关的写法：true → slider，false → off。
func normalizeCaptchaMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "image", "text", "char", "character":
		return admin.CaptchaModeImage
	case "", "on", "true", "1", "yes", "slider", "drag":
		return admin.CaptchaModeSlider
	case "off", "none", "false", "0", "no":
		return admin.CaptchaModeOff
	default:
		return admin.CaptchaModeSlider
	}
}

// displayCaptchaMode 把模式转成日志里好读的中文描述。
func displayCaptchaMode(mode string) string {
	switch mode {
	case admin.CaptchaModeSlider:
		return "滑块拼图"
	case admin.CaptchaModeImage:
		return "字符验证码"
	default:
		return "已关闭"
	}
}

func normalizeAddr(addr string) string {
	if strings.HasPrefix(addr, ":") {
		return addr
	}
	if strings.HasPrefix(addr, "0.0.0.0:") {
		return ":" + strings.TrimPrefix(addr, "0.0.0.0:")
	}
	return addr
}

// siteInfo 返回站点元信息，可用环境变量覆盖。
func siteInfo() web.SiteInfo {
	return web.SiteInfo{
		Title:       env("BLOG_TITLE", "我的博客"),
		Description: env("BLOG_DESCRIPTION", "记录技术、工程与思考的个人空间"),
		Author:      env("BLOG_AUTHOR", "站长"),
		Bio:         env("BLOG_BIO", "写代码，也写点别的。"),
		GitHub:      env("BLOG_GITHUB", "https://github.com/"),
		Email:       env("BLOG_EMAIL", "hello@example.com"),
		ICP:         env("BLOG_ICP", ""),
	}
}
