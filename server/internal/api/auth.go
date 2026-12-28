package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/eventhorizonsky/venera/server/internal/auth"
	"github.com/eventhorizonsky/venera/server/internal/store"
)

const sessionCookieName = "venera_session"

var (
	errUnauthorized = errors.New("unauthorized")
	usernameRe      = regexp.MustCompile(`^[A-Za-z0-9_.-]{3,32}$`)
)

// principal 是当前请求的认证主体：静态 API Token 或登录会话。
type principal struct {
	Kind     string // "token" | "session"
	Role     string // admin | viewer
	Username string
	User     *store.User
	Session  *store.Session
}

type principalKey struct{}

func withPrincipal(ctx context.Context, p *principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

func principalFrom(r *http.Request) *principal {
	if p, ok := r.Context().Value(principalKey{}).(*principal); ok {
		return p
	}
	return nil
}

func isAdminRequest(r *http.Request) bool {
	p := principalFrom(r)
	return p != nil && p.Role == "admin"
}

// authState 保存登录限流器与初始化互斥锁。
type authState struct {
	setupMu sync.Mutex
	limiter *loginLimiter
}

type loginAttempt struct {
	fails       int
	first       time.Time
	lockedUntil time.Time
}

type loginLimiter struct {
	mu sync.Mutex
	m  map[string]*loginAttempt
}

func newLoginLimiter() *loginLimiter { return &loginLimiter{m: map[string]*loginAttempt{}} }

const (
	loginWindow   = 10 * time.Minute
	loginMaxFails = 8
	loginLockout  = 5 * time.Minute
)

// allow 返回是否允许尝试；被锁时同时返回剩余秒数。
func (l *loginLimiter) allow(key string) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if len(l.m) > 4096 {
		for k, a := range l.m {
			if now.Sub(a.first) > loginWindow && now.After(a.lockedUntil) {
				delete(l.m, k)
			}
		}
	}
	a, ok := l.m[key]
	if !ok {
		return true, 0
	}
	if now.Before(a.lockedUntil) {
		return false, int(a.lockedUntil.Sub(now).Seconds()) + 1
	}
	if now.Sub(a.first) > loginWindow {
		delete(l.m, key)
		return true, 0
	}
	return true, 0
}

func (l *loginLimiter) fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	a, ok := l.m[key]
	if !ok || now.Sub(a.first) > loginWindow {
		l.m[key] = &loginAttempt{fails: 1, first: now}
		return
	}
	a.fails++
	if a.fails >= loginMaxFails {
		a.lockedUntil = now.Add(loginLockout)
		a.fails = 0
		a.first = now
	}
}

func (l *loginLimiter) reset(key string) {
	l.mu.Lock()
	delete(l.m, key)
	l.mu.Unlock()
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

func isPrivateIP(ipStr string) bool {
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate()
}

// resolvePrincipal 从 Bearer / X-Api-Token / 会话 Cookie 中识别请求主体。
func (s *Server) resolvePrincipal(r *http.Request) (*principal, error) {
	tok := bearerToken(r)
	if tok == "" {
		tok = r.Header.Get("X-Api-Token")
	}
	if tok == "" && (strings.HasPrefix(r.URL.Path, "/api/v1/media/") || r.URL.Path == "/api/v1/jobs/events") {
		tok = r.URL.Query().Get("token")
	}
	if tok != "" {
		if s.cfg.Token != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(s.cfg.Token)) == 1 {
			return &principal{Kind: "token", Role: "admin", Username: "api-token"}, nil
		}
		// 静态 Token 已配置但请求带了错误的 Bearer：不再回退 Cookie（避免掩盖客户端配置错误）
		if s.cfg.Token != "" || strings.HasPrefix(r.URL.Path, "/api/v1/media/") {
			return nil, errUnauthorized
		}
	}
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return nil, nil
	}
	sess, user, err := s.st.GetSessionWithUser(auth.HashToken(c.Value))
	if err != nil || sess == nil || user == nil {
		return nil, nil
	}
	return &principal{Kind: "session", Role: user.Role, Username: user.Username, User: user, Session: sess}, nil
}

func (s *Server) sessionTTL(remember bool) time.Duration {
	if remember {
		if s.cfg.RememberTTL > 0 {
			return s.cfg.RememberTTL
		}
		return 30 * 24 * time.Hour
	}
	if s.cfg.SessionTTL > 0 {
		return s.cfg.SessionTTL
	}
	return 24 * time.Hour
}

func (s *Server) isHTTPS(r *http.Request) bool {
	if r.TLS != nil || s.cfg.SecureCookie {
		return true
	}
	return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, token string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookieName, Value: token, Path: "/", HttpOnly: true,
		Secure: s.isHTTPS(r), SameSite: http.SameSiteLaxMode,
		MaxAge: int(ttl.Seconds()), Expires: time.Now().Add(ttl),
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookieName, Value: "", Path: "/", HttpOnly: true,
		Secure: s.isHTTPS(r), SameSite: http.SameSiteLaxMode, MaxAge: -1, Expires: time.Unix(0, 0),
	})
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request, user *store.User, remember bool) (*store.Session, string, error) {
	token, err := auth.NewToken()
	if err != nil {
		return nil, "", err
	}
	csrf, err := auth.NewToken()
	if err != nil {
		return nil, "", err
	}
	ttl := s.sessionTTL(remember)
	now := time.Now()
	sess := &store.Session{
		ID: auth.RandomID(), UserID: user.ID, TokenHash: auth.HashToken(token), CSRFToken: csrf,
		TTLSeconds: int64(ttl.Seconds()), CreatedAt: now, LastSeenAt: now, ExpiresAt: now.Add(ttl),
		UserAgent: truncateStr(r.UserAgent(), 200), IP: clientIP(r),
	}
	if err := s.st.CreateSession(sess); err != nil {
		return nil, "", err
	}
	s.setSessionCookie(w, r, token, ttl)
	return sess, token, nil
}

func truncateStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// audit 写审计日志（失败不影响主流程）。
func (s *Server) audit(r *http.Request, p *principal, action, target, detail, status string) {
	e := store.AuditEntry{Action: action, Target: target, Detail: detail, Status: status}
	if r != nil {
		e.IP = clientIP(r)
	}
	if p != nil {
		e.Username = p.Username
		if p.User != nil {
			e.UserID = p.User.ID
		}
	}
	s.st.AppendAudit(e)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": msg, "code": code})
}

// ---------- 公开认证端点 ----------

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	n, err := s.st.CountUsers()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	out := map[string]any{
		"setupRequired":     n == 0,
		"authenticated":     false,
		"bootstrapRequired": s.cfg.Token != "",
		"version":           s.cfg.Version,
		"rememberDays":      30,
		"sessionHours":      int(s.sessionTTL(false).Hours()),
	}
	if p, _ := s.resolvePrincipal(r); p != nil && p.Kind == "session" && p.Session != nil {
		out["authenticated"] = true
		out["user"] = p.User
		out["csrfToken"] = p.Session.CSRFToken
		out["expiresAt"] = p.Session.ExpiresAt
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleAuthSetup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username       string `json:"username"`
		Password       string `json:"password"`
		BootstrapToken string `json:"bootstrapToken"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid json")
		return
	}
	s.auth.setupMu.Lock()
	defer s.auth.setupMu.Unlock()
	n, err := s.st.CountUsers()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if n > 0 {
		writeErr(w, http.StatusConflict, "already_initialized", "系统已初始化，请直接登录")
		return
	}
	if s.cfg.Token != "" {
		if subtle.ConstantTimeCompare([]byte(req.BootstrapToken), []byte(s.cfg.Token)) != 1 {
			s.audit(r, nil, "auth.setup", req.Username, "初始化校验失败：引导令牌不匹配", "fail")
			writeErr(w, http.StatusForbidden, "bad_bootstrap", "引导令牌不正确（请填写服务端 VENERA_TOKEN）")
			return
		}
	} else if !isPrivateIP(clientIP(r)) {
		writeErr(w, http.StatusForbidden, "setup_forbidden", "首次初始化仅允许从局域网/本机发起，或先配置 VENERA_TOKEN")
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if !usernameRe.MatchString(req.Username) {
		writeErr(w, http.StatusBadRequest, "bad_username", "用户名需为 3~32 位字母、数字、下划线、点或连字符")
		return
	}
	if err := auth.ValidatePassword(req.Password, req.Username); err != nil {
		writeErr(w, http.StatusBadRequest, "weak_password", err.Error())
		return
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	user, err := s.st.CreateUser(req.Username, hash, "admin")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	_ = s.st.TouchUserLogin(user.ID)
	sess, _, err := s.createSession(w, r, user, true)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	p := &principal{Kind: "session", Role: "admin", Username: user.Username, User: user, Session: sess}
	s.audit(r, p, "auth.setup", user.Username, "首次初始化并创建管理员账号", "ok")
	writeJSON(w, http.StatusCreated, map[string]any{"user": user, "csrfToken": sess.CSRFToken, "expiresAt": sess.ExpiresAt})
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Remember bool   `json:"remember"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid json")
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	ip := clientIP(r)
	key := ip + "|" + strings.ToLower(req.Username)
	if ok, wait := s.auth.limiter.allow(key); !ok {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": "登录尝试过于频繁，请稍后再试", "code": "rate_limited", "retryAfter": wait,
		})
		return
	}
	user, err := s.st.GetUserByUsername(req.Username)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if user == nil || !auth.VerifyPassword(req.Password, user.PasswordHash) {
		s.auth.limiter.fail(key)
		s.audit(r, &principal{Username: req.Username}, "auth.login", req.Username, "用户名或密码错误", "fail")
		writeErr(w, http.StatusUnauthorized, "invalid_credentials", "用户名或密码错误")
		return
	}
	if user.Disabled {
		s.auth.limiter.fail(key)
		s.audit(r, &principal{Username: user.Username, User: user}, "auth.login", user.Username, "账号已禁用", "fail")
		writeErr(w, http.StatusForbidden, "account_disabled", "账号已被禁用")
		return
	}
	s.auth.limiter.reset(key)
	sess, _, err := s.createSession(w, r, user, req.Remember)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	_ = s.st.TouchUserLogin(user.ID)
	p := &principal{Kind: "session", Role: user.Role, Username: user.Username, User: user, Session: sess}
	s.audit(r, p, "auth.login", user.Username, "登录成功", "ok")
	writeJSON(w, http.StatusOK, map[string]any{
		"user": user, "csrfToken": sess.CSRFToken, "expiresAt": sess.ExpiresAt,
	})
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		if sess, user, _ := s.st.GetSessionWithUser(auth.HashToken(c.Value)); sess != nil && user != nil {
			_ = s.st.DeleteSession(sess.ID)
			p := &principal{Kind: "session", Role: user.Role, Username: user.Username, User: user, Session: sess}
			s.audit(r, p, "auth.logout", user.Username, "退出登录", "ok")
		}
	}
	s.clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------- 需要登录的认证端点 ----------

func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	if p == nil {
		writeErr(w, http.StatusUnauthorized, "unauthorized", "未登录")
		return
	}
	out := map[string]any{"kind": p.Kind, "role": p.Role, "username": p.Username}
	if p.User != nil {
		out["user"] = p.User
	}
	if p.Session != nil {
		out["csrfToken"] = p.Session.CSRFToken
		out["expiresAt"] = p.Session.ExpiresAt
		out["sessionId"] = p.Session.ID
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	if p == nil || p.Kind != "session" || p.User == nil || p.Session == nil {
		writeErr(w, http.StatusBadRequest, "not_session", "仅登录账号可修改密码")
		return
	}
	var req struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid json")
		return
	}
	fresh, err := s.st.GetUserByID(p.User.ID)
	if err != nil || fresh == nil {
		writeErr(w, http.StatusUnauthorized, "unauthorized", "账号不存在")
		return
	}
	if !auth.VerifyPassword(req.CurrentPassword, fresh.PasswordHash) {
		s.audit(r, p, "auth.password", p.Username, "修改密码失败：当前密码不正确", "fail")
		writeErr(w, http.StatusBadRequest, "wrong_password", "当前密码不正确")
		return
	}
	if err := auth.ValidatePassword(req.NewPassword, p.Username); err != nil {
		writeErr(w, http.StatusBadRequest, "weak_password", err.Error())
		return
	}
	hash, err := auth.HashPassword(req.NewPassword)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if err := s.st.SetUserPassword(p.User.ID, hash); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	// 其他设备上的会话全部失效，当前会话保留
	_ = s.st.DeleteUserSessions(p.User.ID, p.Session.ID)
	s.audit(r, p, "auth.password", p.Username, "修改密码成功，其他会话已失效", "ok")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
