package admin

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tmiqpl/blog/internal/auth"
	"github.com/tmiqpl/blog/internal/store"
)

// loginForTest 走完整的滑块登录流程，返回会话 ID 与会话 CSRF 令牌。
func loginForTest(t *testing.T, env *testEnv) (sessionID, csrf string) {
	t.Helper()

	ch := fetchChallenge(t, env.server)
	verify := postJSON(env.server, "/admin/captcha/verify", sliderVerifyRequest{
		Token: ch.Token, X: 200, DurationMS: 900, Track: sliderDrag(200).Track,
	}, testCSRF)

	var verified struct {
		OK     bool   `json:"ok"`
		Ticket string `json:"ticket"`
	}
	if err := json.Unmarshal(verify.Body.Bytes(), &verified); err != nil {
		t.Fatalf("解析校验结果失败: %v", err)
	}
	if !verified.OK {
		t.Fatalf("滑块校验未通过：%s", verify.Body.String())
	}

	rec := doRequest(env.server, http.MethodPost, "/admin/login",
		sliderLoginForm(verified.Ticket), baseCookies(nil))
	sessionID = sessionCookieOf(rec)
	if sessionID == "" {
		t.Fatalf("登录失败，状态码 %d", rec.Code)
	}
	return sessionID, sessionCSRF(t, env.server, sessionID)
}

func TestPathIDRejectsTrailingGarbage(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/admin/posts/12abc/edit", nil)
	req.SetPathValue("id", "12abc")

	if _, err := pathID(req, "id"); err == nil {
		t.Error("12abc 不是合法 ID，应返回错误")
	}

	req.SetPathValue("id", "12")
	id, err := pathID(req, "id")
	if err != nil || id != 12 {
		t.Errorf("pathID(12) = %d, %v", id, err)
	}
}

func TestAdminPagesAreNoStore(t *testing.T) {
	env := newTestServerWithSlider(t, CaptchaModeSlider, wideTolerance())

	login := doRequest(env.server, http.MethodGet, "/admin/login", nil, nil)
	if cc := login.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("登录页 Cache-Control = %q，应包含 no-store", cc)
	}

	sessionID, _ := loginForTest(t, env)
	dashboard := doRequest(env.server, http.MethodGet, "/admin", nil,
		map[string]string{auth.SessionCookieName: sessionID})
	if cc := dashboard.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("后台页面 Cache-Control = %q，应包含 no-store", cc)
	}
}

func TestTagUpdateRejectsInvalidSlug(t *testing.T) {
	env := newTestServerWithSlider(t, CaptchaModeSlider, wideTolerance())
	sessionID, csrf := loginForTest(t, env)

	if _, _, err := env.store.UpsertPost(store.PostInput{
		Title: "文章", Slug: "post-a", Content: "正文", Published: true, Tags: []string{"标签"},
	}); err != nil {
		t.Fatalf("准备文章失败: %v", err)
	}
	tags, err := env.store.ListTagsAdmin()
	if err != nil || len(tags) != 1 {
		t.Fatalf("读取标签失败: %v", err)
	}

	rec := doRequest(env.server, http.MethodPost, "/admin/tags/"+strconv.FormatInt(tags[0].ID, 10),
		url.Values{
			auth.CSRFFormField: {csrf},
			"name":             {"标签"},
			"slug":             {"../evil"},
		},
		map[string]string{auth.SessionCookieName: sessionID})

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("应重定向回列表页，实际 %d", rec.Code)
	}
	got, err := env.store.GetTagBySlug("../evil")
	if err == nil || got != nil {
		t.Error("非法 slug 不应被写入数据库")
	}
}

func TestSettingsEmailValidation(t *testing.T) {
	env := newTestServerWithSlider(t, CaptchaModeSlider, wideTolerance())
	sessionID, csrf := loginForTest(t, env)

	form := url.Values{
		auth.CSRFFormField: {"{csrf}"},
		"site_title":       {"测试站点"},
		"site_email":       {"not-an-email"},
	}
	form.Set(auth.CSRFFormField, csrf)

	rec := doRequest(env.server, http.MethodPost, "/admin/settings", form,
		map[string]string{auth.SessionCookieName: sessionID})

	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("非法邮箱应返回 422，实际 %d", rec.Code)
	}
	if v, _ := env.store.GetSetting(store.SettingSiteEmail); v == "not-an-email" {
		t.Error("非法邮箱不应写入数据库")
	}
}

func TestFlashKindIsAllowlisted(t *testing.T) {
	env := newTestServer(t, CaptchaModeOff)
	value := base64.RawURLEncoding.EncodeToString([]byte("evil onclick=x|提示"))

	req := httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.AddCookie(&http.Cookie{Name: flashCookieName, Value: value})
	rec := httptest.NewRecorder()

	flash := env.server.popFlash(rec, req)
	if flash == nil {
		t.Fatal("应解析出提示消息")
	}
	if flash.Kind != "info" {
		t.Errorf("非法的 Kind %q 应回退为 info", flash.Kind)
	}
	if flash.Message != "提示" {
		t.Errorf("消息 = %q", flash.Message)
	}
}

func TestClientKeyIgnoresUnparsableRemoteAddr(t *testing.T) {
	env := newTestServer(t, CaptchaModeOff)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "not-an-address"
	if got := env.server.clientKey(req); got != "unknown" {
		t.Errorf("clientKey = %q，期望 unknown（避免每次请求都换 key 绕过限流）", got)
	}

	req.RemoteAddr = "192.0.2.9:1234"
	if got := env.server.clientKey(req); got != "192.0.2.9" {
		t.Errorf("clientKey = %q，期望 192.0.2.9", got)
	}
}

func TestSliderSuccessDoesNotConsumeRateLimit(t *testing.T) {
	env := newTestServerWithSlider(t, CaptchaModeSlider, wideTolerance())
	env.server.sliderLimiter = auth.NewLimiter(2, time.Minute)

	for i := 0; i < 3; i++ {
		ch := fetchChallenge(t, env.server)
		rec := postJSON(env.server, "/admin/captcha/verify", sliderVerifyRequest{
			Token: ch.Token, X: 200, DurationMS: 900, Track: sliderDrag(200).Track,
		}, testCSRF)

		if rec.Code == http.StatusTooManyRequests {
			t.Fatalf("第 %d 次成功校验被限流：成功不应消耗失败额度", i+1)
		}
	}
}

func TestCaptchaChallengesRateLimited(t *testing.T) {
	env := newTestServer(t, CaptchaModeImage)
	env.server.challengeLimiter = auth.NewLimiter(3, time.Minute)

	for i := 0; i < 3; i++ {
		if rec := doRequest(env.server, http.MethodGet, "/admin/captcha", nil, nil); rec.Code != http.StatusOK {
			t.Fatalf("第 %d 次请求不应被限流，实际 %d", i+1, rec.Code)
		}
	}
	rec := doRequest(env.server, http.MethodGet, "/admin/captcha", nil, nil)
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("超出额度应返回 429，实际 %d", rec.Code)
	}
}

func TestUsernameChangeForcesRelogin(t *testing.T) {
	env := newTestServerWithSlider(t, CaptchaModeSlider, wideTolerance())
	sessionID, csrf := loginForTest(t, env)

	form := url.Values{
		auth.CSRFFormField: {csrf},
		"current_password": {testPass},
		"username":         {"new-admin"},
	}
	rec := doRequest(env.server, http.MethodPost, "/admin/account", form,
		map[string]string{auth.SessionCookieName: sessionID})

	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "/admin/login") {
		t.Fatalf("改用户名后应跳转到登录页，实际 %d %q", rec.Code, rec.Header().Get("Location"))
	}

	// 旧会话必须失效
	after := doRequest(env.server, http.MethodGet, "/admin", nil,
		map[string]string{auth.SessionCookieName: sessionID})
	if after.Code != http.StatusSeeOther {
		t.Errorf("旧会话应失效并跳转登录，实际 %d", after.Code)
	}

	if v, _ := env.store.GetSetting(store.SettingAdminUsername); v != "new-admin" {
		t.Errorf("用户名 = %q，期望 new-admin", v)
	}
}

func TestAdminStaticDirectoryListingDisabled(t *testing.T) {
	env := newTestServer(t, CaptchaModeOff)

	if rec := doRequest(env.server, http.MethodGet, "/admin/static/css/", nil, nil); rec.Code != http.StatusNotFound {
		t.Errorf("后台静态目录列表应返回 404，实际 %d", rec.Code)
	}
	if rec := doRequest(env.server, http.MethodGet, "/admin/static/css/admin.css", nil, nil); rec.Code != http.StatusOK {
		t.Errorf("后台静态文件应可访问，实际 %d", rec.Code)
	}
}

func TestAdminPagesHaveNoInlineScript(t *testing.T) {
	env := newTestServerWithSlider(t, CaptchaModeSlider, wideTolerance())
	sessionID, _ := loginForTest(t, env)

	for _, target := range []string{"/admin/login", "/admin"} {
		cookies := map[string]string{}
		if target == "/admin" {
			cookies[auth.SessionCookieName] = sessionID
		}
		body := doRequest(env.server, http.MethodGet, target, nil, cookies).Body.String()

		for i := 0; i < len(body); i++ {
			if !strings.HasPrefix(body[i:], "<script") {
				continue
			}
			end := strings.IndexByte(body[i:], '>')
			if end < 0 {
				t.Fatalf("%s: <script> 未闭合", target)
			}
			if tag := body[i : i+end+1]; !strings.Contains(tag, "src=") {
				t.Errorf("%s 含内联脚本，会被 CSP 拦截: %s", target, tag)
			}
		}
	}
}
