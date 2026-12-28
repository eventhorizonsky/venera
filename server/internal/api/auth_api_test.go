package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/eventhorizonsky/venera/server/internal/jobs"
	"github.com/eventhorizonsky/venera/server/internal/model"
	"github.com/eventhorizonsky/venera/server/internal/store"
)

const testBootstrapToken = "bootstrap-token-1234567890"

func newAPIStore(t *testing.T) *store.Store {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data"), filepath.Join(dir, "lib"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func newAPIServerFor(t *testing.T, st *store.Store, token string) *httptest.Server {
	t.Helper()
	srv := New(Deps{
		Config: Config{
			Token: token, Version: "test-version", LibraryDir: st.LibraryDir(), DataDir: st.DataDir(),
			SessionTTL: time.Hour, RememberTTL: 24 * time.Hour, Workers: 2, GlobalRPS: 3,
		},
		Store:    st,
		Settings: jobs.NewSettingsStore(jobs.DefaultSettings()),
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func newAPIEnv(t *testing.T, token string) (*store.Store, *httptest.Server) {
	st := newAPIStore(t)
	return st, newAPIServerFor(t, st, token)
}

func newClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Jar: jar, Timeout: 15 * time.Second}
}

func callJSON(t *testing.T, c *http.Client, method, url string, body any, headers map[string]string) (int, map[string]any, *http.Response) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out, resp
}

func setupAdminAccount(t *testing.T, c *http.Client, base string) (map[string]any, string) {
	t.Helper()
	code, m, _ := callJSON(t, c, "POST", base+"/api/v1/auth/setup", map[string]any{
		"username": "admin", "password": "AdminPass123", "bootstrapToken": testBootstrapToken,
	}, nil)
	if code != http.StatusCreated {
		t.Fatalf("setup failed: %d %v", code, m)
	}
	csrf, _ := m["csrfToken"].(string)
	if csrf == "" {
		t.Fatal("setup response missing csrfToken")
	}
	return m, csrf
}

func TestAuthSetupLoginPersistenceAndCSRF(t *testing.T) {
	st, ts := newAPIEnv(t, testBootstrapToken)
	base := ts.URL
	c := newClient(t)

	code, m, _ := callJSON(t, c, "GET", base+"/api/v1/auth/status", nil, nil)
	if code != 200 || m["setupRequired"] != true || m["bootstrapRequired"] != true || m["authenticated"] != false {
		t.Fatalf("initial status unexpected: %d %v", code, m)
	}
	// 未初始化时受保护 API 拒绝匿名访问
	if code, _, _ := callJSON(t, c, "GET", base+"/api/v1/admin/overview", nil, nil); code != 401 {
		t.Fatalf("anonymous overview = %d, want 401", code)
	}
	// 引导令牌错误 → 403
	if code, _, _ := callJSON(t, c, "POST", base+"/api/v1/auth/setup", map[string]any{
		"username": "admin", "password": "AdminPass123", "bootstrapToken": "wrong-token",
	}, nil); code != 403 {
		t.Fatalf("setup with wrong bootstrap token = %d, want 403", code)
	}
	// 弱密码 → 400
	if code, _, _ := callJSON(t, c, "POST", base+"/api/v1/auth/setup", map[string]any{
		"username": "admin", "password": "short", "bootstrapToken": testBootstrapToken,
	}, nil); code != 400 {
		t.Fatalf("setup with weak password = %d, want 400", code)
	}
	code, setup, resp := callJSON(t, c, "POST", base+"/api/v1/auth/setup", map[string]any{
		"username": "admin", "password": "AdminPass123", "bootstrapToken": testBootstrapToken,
	}, nil)
	if code != 201 {
		t.Fatalf("setup = %d %v", code, setup)
	}
	csrf := setup["csrfToken"].(string)
	cookies := resp.Cookies()
	if len(cookies) == 0 || cookies[0].Name != sessionCookieName {
		t.Fatalf("session cookie missing: %v", cookies)
	}
	ck := cookies[0]
	if !ck.HttpOnly || ck.SameSite != http.SameSiteLaxMode || ck.Path != "/" || ck.MaxAge <= 0 {
		t.Fatalf("cookie attributes insecure: %+v", ck)
	}
	// 重复初始化必须被拒绝
	if code, _, _ := callJSON(t, newClient(t), "POST", base+"/api/v1/auth/setup", map[string]any{
		"username": "admin2", "password": "AdminPass456", "bootstrapToken": testBootstrapToken,
	}, nil); code != 409 {
		t.Fatalf("second setup = %d, want 409", code)
	}

	// 会话访问
	code, me, _ := callJSON(t, c, "GET", base+"/api/v1/auth/me", nil, nil)
	if code != 200 || me["username"] != "admin" || me["csrfToken"] != csrf || me["role"] != "admin" {
		t.Fatalf("me = %d %v", code, me)
	}
	code, ov, _ := callJSON(t, c, "GET", base+"/api/v1/admin/overview", nil, nil)
	if code != 200 {
		t.Fatalf("overview with session = %d %v", code, ov)
	}
	if _, ok := ov["stats"]; !ok {
		t.Fatalf("overview missing stats: %v", ov)
	}
	// 静态 Token 仍兼容 App 客户端
	code, _, _ = callJSON(t, newClient(t), "GET", base+"/api/v1/admin/overview", nil, map[string]string{"Authorization": "Bearer " + testBootstrapToken})
	if code != 200 {
		t.Fatalf("overview with bearer token = %d", code)
	}

	// CSRF：写操作必须带 X-CSRF-Token
	settingsBody := map[string]any{
		"maxAttempts": 0, "retryBaseSeconds": 2, "retryMaxSeconds": 1800,
		"downloadConcurrency": 8, "autoDownloadFavorites": true, "maxLibraryBytes": 0,
	}
	if code, m, _ := callJSON(t, c, "PUT", base+"/api/v1/admin/settings", settingsBody, nil); code != 403 || m["code"] != "csrf" {
		t.Fatalf("PUT settings without CSRF = %d %v", code, m)
	}
	code, m, _ = callJSON(t, c, "PUT", base+"/api/v1/admin/settings", settingsBody, map[string]string{"X-CSRF-Token": csrf})
	if code != 200 {
		t.Fatalf("PUT settings with CSRF = %d %v", code, m)
	}
	code, m, _ = callJSON(t, c, "GET", base+"/api/v1/admin/settings", nil, nil)
	if code != 200 || m["settings"].(map[string]any)["downloadConcurrency"].(float64) != 8 {
		t.Fatalf("settings not applied: %d %v", code, m)
	}
	var persisted jobs.Settings
	if ok, err := st.GetSetting("runtime_settings", &persisted); err != nil || !ok || persisted.DownloadConcurrency != 8 {
		t.Fatalf("runtime settings not persisted: ok=%v err=%v %+v", ok, err, persisted)
	}

	// 重启服务（同一 SQLite）：会话仍然有效
	ts2 := newAPIServerFor(t, st, testBootstrapToken)
	code, me, _ = callJSON(t, c, "GET", ts2.URL+"/api/v1/auth/me", nil, nil)
	if code != 200 || me["username"] != "admin" {
		t.Fatalf("session should survive restart: %d %v", code, me)
	}
	// 旧服务仍可访问；注销后同一 Cookie 失效
	code, _, _ = callJSON(t, c, "POST", base+"/api/v1/auth/logout", map[string]any{}, map[string]string{"X-CSRF-Token": csrf})
	if code != 200 {
		t.Fatalf("logout = %d", code)
	}
	if code, _, _ := callJSON(t, c, "GET", ts2.URL+"/api/v1/auth/me", nil, nil); code != 401 {
		t.Fatalf("after logout me = %d, want 401", code)
	}

	// 登录：错误密码 401，正确密码 200
	c2 := newClient(t)
	if code, _, _ := callJSON(t, c2, "POST", base+"/api/v1/auth/login", map[string]any{"username": "admin", "password": "WrongPass999"}, nil); code != 401 {
		t.Fatalf("wrong password = %d, want 401", code)
	}
	code, login, _ := callJSON(t, c2, "POST", base+"/api/v1/auth/login", map[string]any{"username": "ADMIN", "password": "AdminPass123", "remember": true}, nil)
	if code != 200 || login["csrfToken"] == "" {
		t.Fatalf("login = %d %v", code, login)
	}
	if code, _, _ := callJSON(t, c2, "GET", base+"/api/v1/auth/me", nil, nil); code != 200 {
		t.Fatalf("me after login = %d", code)
	}
	// 审计日志包含初始化与登录
	adminCSRF := login["csrfToken"].(string)
	code, audit, _ := callJSON(t, c2, "GET", base+"/api/v1/admin/audit?limit=50", nil, map[string]string{"X-CSRF-Token": adminCSRF})
	if code != 200 {
		t.Fatalf("audit = %d %v", code, audit)
	}
	actions := map[string]bool{}
	for _, it := range audit["items"].([]any) {
		actions[it.(map[string]any)["action"].(string)] = true
	}
	for _, want := range []string{"auth.setup", "auth.login", "settings.update"} {
		if !actions[want] {
			t.Errorf("audit missing %q; got %v", want, actions)
		}
	}
}

func TestViewerIsReadOnlyAndAccountGuards(t *testing.T) {
	st, ts := newAPIEnv(t, testBootstrapToken)
	base := ts.URL
	admin := newClient(t)
	setup, csrf := setupAdminAccount(t, admin, base)
	adminID := int64(setup["user"].(map[string]any)["id"].(float64))

	// 创建只读成员
	code, m, _ := callJSON(t, admin, "POST", base+"/api/v1/admin/users", map[string]any{
		"username": "reader", "password": "ReaderPass123", "role": "viewer",
	}, map[string]string{"X-CSRF-Token": csrf})
	if code != 201 {
		t.Fatalf("create viewer = %d %v", code, m)
	}
	viewerID := int64(m["user"].(map[string]any)["id"].(float64))

	reader := newClient(t)
	code, lm, _ := callJSON(t, reader, "POST", base+"/api/v1/auth/login", map[string]any{"username": "reader", "password": "ReaderPass123"}, nil)
	if code != 200 {
		t.Fatalf("viewer login = %d %v", code, lm)
	}
	readerCSRF := lm["csrfToken"].(string)
	if code, _, _ := callJSON(t, reader, "GET", base+"/api/v1/admin/overview", nil, nil); code != 200 {
		t.Fatalf("viewer overview = %d, want 200", code)
	}
	// 只读成员写操作 → 403 readonly
	settingsBody := map[string]any{"maxAttempts": 0, "retryBaseSeconds": 2, "retryMaxSeconds": 1800, "downloadConcurrency": 8, "autoDownloadFavorites": true, "maxLibraryBytes": 0}
	if code, m, _ := callJSON(t, reader, "PUT", base+"/api/v1/admin/settings", settingsBody, map[string]string{"X-CSRF-Token": readerCSRF}); code != 403 || m["code"] != "readonly" {
		t.Fatalf("viewer write = %d %v", code, m)
	}
	if code, _, _ := callJSON(t, reader, "GET", base+"/api/v1/admin/users", nil, nil); code != 403 {
		t.Fatalf("viewer users = %d, want 403", code)
	}
	// 管理员不能删除/禁用自己
	if code, _, _ := callJSON(t, admin, "DELETE", base+"/api/v1/admin/users/"+itoa(adminID), nil, map[string]string{"X-CSRF-Token": csrf}); code != 409 {
		t.Fatalf("delete self = %d, want 409", code)
	}
	if code, _, _ := callJSON(t, admin, "PATCH", base+"/api/v1/admin/users/"+itoa(adminID), map[string]any{"disabled": true}, map[string]string{"X-CSRF-Token": csrf}); code != 409 {
		t.Fatalf("disable self = %d, want 409", code)
	}
	// 重置成员密码：其现有会话立即失效
	code, _, _ = callJSON(t, admin, "PATCH", base+"/api/v1/admin/users/"+itoa(viewerID), map[string]any{"password": "NewReaderPass456"}, map[string]string{"X-CSRF-Token": csrf})
	if code != 200 {
		t.Fatalf("reset viewer password = %d", code)
	}
	if code, _, _ := callJSON(t, reader, "GET", base+"/api/v1/auth/me", nil, nil); code != 401 {
		t.Fatalf("old viewer session should be revoked, got %d", code)
	}
	reader2 := newClient(t)
	if code, _, _ := callJSON(t, reader2, "POST", base+"/api/v1/auth/login", map[string]any{"username": "reader", "password": "NewReaderPass456"}, nil); code != 200 {
		t.Fatalf("viewer login with new password = %d", code)
	}
	// 禁用成员后不能登录
	if code, _, _ := callJSON(t, admin, "PATCH", base+"/api/v1/admin/users/"+itoa(viewerID), map[string]any{"disabled": true}, map[string]string{"X-CSRF-Token": csrf}); code != 200 {
		t.Fatalf("disable viewer = %d", code)
	}
	if code, _, _ := callJSON(t, newClient(t), "POST", base+"/api/v1/auth/login", map[string]any{"username": "reader", "password": "NewReaderPass456"}, nil); code != 403 {
		t.Fatalf("disabled viewer login = %d, want 403", code)
	}
	_ = st
}

func itoa(n int64) string {
	return strconv.FormatInt(n, 10)
}

func TestAdminJobsAPIAndBulk(t *testing.T) {
	st, ts := newAPIEnv(t, testBootstrapToken)
	base := ts.URL
	admin := newClient(t)
	_, csrf := setupAdminAccount(t, admin, base)
	h := map[string]string{"X-CSRF-Token": csrf}

	a, _ := st.CreateJobEx(&model.Job{Source: "jm", ComicID: "a", Title: "Alpha Comic", Origin: "manual"})
	if _, err := st.ClaimNextJobEx(time.Now()); err != nil {
		t.Fatal(err)
	}
	b, _ := st.CreateJobEx(&model.Job{Source: "jm", ComicID: "b", Title: "Beta Comic", Origin: "favorite-sync"})
	claimedB, _ := st.ClaimNextJobEx(time.Now())
	if claimedB == nil {
		t.Fatal("claim b failed")
	}
	_ = st.UpdateJobState(b, model.JobFailed, 0, "", "load comic info: Invalid status code: 500")
	c, _ := st.CreateJobEx(&model.Job{Source: "picacg", ComicID: "c", Title: "Gamma Comic", Origin: "manual"})

	// 列表与过滤
	code, list, _ := callJSON(t, admin, "GET", base+"/api/v1/admin/jobs?limit=10&status=running", nil, nil)
	if code != 200 {
		t.Fatalf("list jobs = %d %v", code, list)
	}
	if int(list["total"].(float64)) != 1 {
		t.Fatalf("running total = %v, want 1", list["total"])
	}
	counts := list["counts"].(map[string]any)
	if int(counts["total"].(float64)) != 3 || int(counts["failed"].(float64)) != 1 || int(counts["pending"].(float64)) != 1 {
		t.Fatalf("counts unexpected: %v", counts)
	}
	code, list, _ = callJSON(t, admin, "GET", base+"/api/v1/admin/jobs?q=Gamma", nil, nil)
	if code != 200 || int(list["total"].(float64)) != 1 {
		t.Fatalf("search jobs = %d %v", code, list)
	}

	// 详情含事件
	code, detail, _ := callJSON(t, admin, "GET", base+"/api/v1/admin/jobs/"+itoa(a), nil, nil)
	if code != 200 {
		t.Fatalf("job detail = %d %v", code, detail)
	}
	evs := detail["events"].([]any)
	if len(evs) < 2 {
		t.Fatalf("expected queued+started events, got %v", evs)
	}

	// 写操作必须带 CSRF
	if code, _, _ := callJSON(t, admin, "POST", base+"/api/v1/admin/jobs/bulk", map[string]any{"action": "pause", "ids": []int64{c}}, nil); code != 403 {
		t.Fatalf("bulk without csrf = %d, want 403", code)
	}
	// 暂停 pending → paused
	code, m, _ := callJSON(t, admin, "POST", base+"/api/v1/admin/jobs/bulk", map[string]any{"action": "pause", "ids": []int64{c}}, h)
	if code != 200 || int(m["affected"].(float64)) != 1 {
		t.Fatalf("bulk pause = %d %v", code, m)
	}
	if j, _ := st.GetJobEx(c); j.Status != model.JobPaused {
		t.Fatalf("job c status = %s, want paused", j.Status)
	}
	// 恢复
	code, m, _ = callJSON(t, admin, "POST", base+"/api/v1/admin/jobs/bulk", map[string]any{"action": "resume", "ids": []int64{c}}, h)
	if code != 200 || int(m["affected"].(float64)) != 1 {
		t.Fatalf("bulk resume = %d %v", code, m)
	}
	if j, _ := st.GetJobEx(c); j.Status != model.JobPending {
		t.Fatalf("job c status = %s, want pending", j.Status)
	}
	// 单任务置顶
	if code, _, _ := callJSON(t, admin, "POST", base+"/api/v1/jobs/"+itoa(c)+"/top", map[string]any{}, h); code != 200 {
		t.Fatalf("top job = %d", code)
	}
	if j, _ := st.GetJobEx(c); j.Priority != 1 {
		t.Fatalf("priority = %d, want 1", j.Priority)
	}
	// 批量重试失败任务
	code, m, _ = callJSON(t, admin, "POST", base+"/api/v1/admin/jobs/bulk", map[string]any{"action": "retry", "ids": []int64{b}}, h)
	if code != 200 || int(m["affected"].(float64)) != 1 {
		t.Fatalf("bulk retry = %d %v", code, m)
	}
	if j, _ := st.GetJobEx(b); j.Status != model.JobPending || j.Attempts != 0 || j.Error != "" {
		t.Fatalf("job b after retry = %+v", j)
	}
	// 再次失败并清理终态
	_, _ = st.ClaimNextJobEx(time.Now())
	_ = st.UpdateJobState(b, model.JobFailed, 0, "", "boom")
	code, m, _ = callJSON(t, admin, "POST", base+"/api/v1/admin/jobs/bulk", map[string]any{"action": "delete-finished", "statuses": []string{"failed"}}, h)
	if code != 200 || int(m["affected"].(float64)) != 1 {
		t.Fatalf("bulk delete-finished = %d %v", code, m)
	}
	if j, _ := st.GetJobEx(b); j != nil {
		t.Fatalf("job b should be deleted, got %+v", j)
	}
	// 审计记录包含批量操作
	code, audit, _ := callJSON(t, admin, "GET", base+"/api/v1/admin/audit?action=jobs.bulk", nil, nil)
	if code != 200 || int(audit["total"].(float64)) < 3 {
		t.Fatalf("audit jobs.bulk = %d %v", code, audit)
	}
}
