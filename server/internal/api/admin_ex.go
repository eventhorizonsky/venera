package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/eventhorizonsky/venera/server/internal/auth"
	"github.com/eventhorizonsky/venera/server/internal/jobs"
	"github.com/eventhorizonsky/venera/server/internal/model"
	"github.com/eventhorizonsky/venera/server/internal/store"
)

// 本文件实现现代化管理 API：总览、任务详情/批量操作、数据源、设备、
// 账号、会话、审计、运行时设置与系统信息。

func parseIDPath(r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	return id, err == nil && id > 0
}

func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	if !isAdminRequest(r) {
		writeErr(w, http.StatusForbidden, "forbidden", "需要管理员权限")
		return false
	}
	return true
}

func dirSize(path string) int64 {
	var total int64
	_ = filepath.Walk(path, func(_ string, info os.FileInfo, err error) error {
		if err == nil && info != nil && !info.IsDir() {
			total += info.Size()
		}
		return nil
	})
	return total
}

func dbSize(dataDir string) int64 {
	var total int64
	for _, suffix := range []string{"nas.db", "nas.db-wal", "nas.db-shm"} {
		if st, err := os.Stat(filepath.Join(dataDir, suffix)); err == nil {
			total += st.Size()
		}
	}
	return total
}

func (s *Server) systemInfo() map[string]any {
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	host, _ := os.Hostname()
	return map[string]any{
		"version":       s.cfg.Version,
		"uptimeSeconds": int64(time.Since(s.started).Seconds()),
		"startedAt":     s.started,
		"goVersion":     runtime.Version(),
		"os":            runtime.GOOS,
		"arch":          runtime.GOARCH,
		"cpu":           runtime.NumCPU(),
		"goroutines":    runtime.NumGoroutine(),
		"memoryAlloc":   mem.Alloc,
		"memorySys":     mem.Sys,
		"hostname":      host,
		"dbBytes":       dbSize(s.cfg.DataDir),
		"partialsBytes": dirSize(filepath.Join(s.cfg.DataDir, "partials")),
		"dataDir":       s.cfg.DataDir,
		"libraryDir":    s.cfg.LibraryDir,
		"workers":       s.cfg.Workers,
		"globalRPS":     s.cfg.GlobalRPS,
		"proxyEnabled":  s.cfg.ProxyConfigured,
		"sourceListURL": s.cfg.SourceListURL,
		"webdavEnabled": s.cfg.EnableWebDAV,
	}
}

// ---------- 总览 ----------

func (s *Server) handleAdminOverview(w http.ResponseWriter, r *http.Request) {
	stats, err := s.st.Stats()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	counts, _ := s.st.JobCountsEx()
	recentJobs, _, _ := s.st.ListJobsEx(store.JobFilter{Limit: 8, Sort: "updated"})
	recentAudit, _, _ := s.st.ListAudit(8, 0, "", "")
	live := []jobs.Live{}
	if s.hub != nil {
		live = s.hub.Snapshot()
	}
	nextRetry := ""
	if t, ok := s.st.NextRetryTime(); ok {
		nextRetry = t.Format(time.RFC3339)
	}
	libBytes, _ := s.st.LibraryBytes()
	writeJSON(w, http.StatusOK, map[string]any{
		"stats":        stats,
		"jobs":         counts,
		"live":         live,
		"recentJobs":   recentJobs,
		"recentAudit":  recentAudit,
		"nextRetryAt":  nextRetry,
		"libraryBytes": libBytes,
		"system":       s.systemInfo(),
		"settings":     s.settings.Get(),
	})
}

// ---------- 任务 ----------

func (s *Server) handleAdminJobDetail(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDPath(r, "id")
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid job id")
		return
	}
	job, err := s.st.GetJobEx(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if job == nil {
		writeErr(w, http.StatusNotFound, "not_found", "job not found")
		return
	}
	events, _ := s.st.ListJobEvents(id, 300)
	pages, _ := s.st.ListJobPages(id, "")
	done, failed := 0, 0
	for _, p := range pages {
		switch p.State {
		case "done":
			done++
		case "failed":
			failed++
		}
	}
	var live any
	if s.hub != nil {
		if l, ok := s.hub.Get(id); ok {
			live = l
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"job": job, "events": events, "pages": pages,
		"pageStats": map[string]any{"done": done, "failed": failed, "total": len(pages)},
		"live":      live,
	})
}

func (s *Server) handleAdminJobEvents(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDPath(r, "id")
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid job id")
		return
	}
	events, err := s.st.ListJobEvents(id, 300)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (s *Server) handleAdminJobsBulk(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action   string   `json:"action"`
		IDs      []int64  `json:"ids"`
		Statuses []string `json:"statuses"`
		Source   string   `json:"source"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid json")
		return
	}
	affected, skipped := 0, 0
	var err error
	interrupt := func(id int64, reason string) {
		if s.dl != nil {
			s.dl.Interrupt(id, reason)
		}
	}
	switch req.Action {
	case "pause-all":
		for _, status := range []string{"pending", "running"} {
			ids, e := s.st.JobIDsByStatus(status)
			if e != nil {
				err = e
				break
			}
			for _, id := range ids {
				res, e := s.st.PauseJobEx(id)
				if e != nil {
					continue
				}
				if res == "" {
					skipped++
					continue
				}
				if res == "pause-requested" {
					interrupt(id, "pause")
				}
				affected++
			}
		}
	case "resume-all":
		ids, e := s.st.JobIDsByStatus("paused")
		err = e
		for _, id := range ids {
			if ok, _ := s.st.ResumeJobEx(id); ok {
				affected++
			}
		}
	case "retry-failed":
		affected64, e := s.st.RetryFailedJobsEx(req.Source)
		affected, err = int(affected64), e
	case "delete-finished":
		ids, e := s.st.DeleteFinishedJobsEx(req.Statuses)
		err = e
		for _, id := range ids {
			if s.dl != nil {
				s.dl.CleanupJob(id)
			}
			affected++
		}
	case "pause", "resume", "cancel", "retry", "top", "untop", "delete":
		for _, id := range req.IDs {
			switch req.Action {
			case "pause":
				res, e := s.st.PauseJobEx(id)
				if e != nil || res == "" {
					skipped++
					continue
				}
				if res == "pause-requested" {
					interrupt(id, "pause")
				}
				affected++
			case "resume":
				if ok, _ := s.st.ResumeJobEx(id); ok {
					affected++
				} else {
					skipped++
				}
			case "cancel":
				res, e := s.st.CancelJobEx(id)
				if e != nil || res == "" {
					skipped++
					continue
				}
				if res == "cancel-requested" {
					interrupt(id, "cancel")
				}
				affected++
			case "retry":
				if ok, _ := s.st.RetryJobEx(id); ok {
					affected++
				} else {
					skipped++
				}
			case "top", "untop":
				prio := 1
				if req.Action == "untop" {
					prio = 0
				}
				if ok, _ := s.st.SetJobPriorityEx(id, prio); ok {
					affected++
				} else {
					skipped++
				}
			case "delete":
				ok, e := s.st.DeleteJobEx(id)
				if errors.Is(e, store.ErrJobRunning) || !ok {
					skipped++
					continue
				}
				if s.dl != nil {
					s.dl.CleanupJob(id)
				}
				affected++
			}
		}
	default:
		writeErr(w, http.StatusBadRequest, "bad_request", "unknown action: "+req.Action)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if s.hub != nil {
		s.hub.BumpState()
	}
	s.audit(r, principalFrom(r), "jobs.bulk", req.Action, fmt.Sprintf("affected=%d skipped=%d", affected, skipped), "ok")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "affected": affected, "skipped": skipped})
}

// ---------- 数据源 / 设备 ----------

func (s *Server) handleAdminSources(w http.ResponseWriter, r *http.Request) {
	stats, err := s.st.SourceStatsEx()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	installed := map[string]bool{}
	list := []map[string]any{}
	if s.src != nil {
		for _, src := range s.src.List() {
			installed[src.Key] = true
			item := map[string]any{
				"key": src.Key, "name": src.Name, "version": src.Version, "installed": true,
			}
			if st, ok := stats[src.Key]; ok {
				item["stats"] = st
				item["credentialsKnown"] = st.CookieCount > 0 || st.HasData
			} else {
				item["credentialsKnown"] = false
			}
			list = append(list, item)
		}
	}
	for key, st := range stats {
		if installed[key] {
			continue
		}
		list = append(list, map[string]any{
			"key": key, "name": key, "version": "", "installed": false, "stats": st,
			"credentialsKnown": st.CookieCount > 0 || st.HasData,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"sources": list})
}

func (s *Server) handleAdminClients(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.ListClientsEx()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"clients": list})
}

func (s *Server) handleAdminDeleteClient(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	id := r.PathValue("id")
	if id == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "missing client id")
		return
	}
	ok, err := s.st.DeleteClient(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if !ok {
		writeErr(w, http.StatusNotFound, "not_found", "client not found")
		return
	}
	s.audit(r, principalFrom(r), "client.delete", id, "删除同步设备及其操作日志", "ok")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------- 账号 ----------

func (s *Server) handleAdminUsers(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	users, err := s.st.ListUsers()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": users})
}

func validRole(role string) bool { return role == "admin" || role == "viewer" }

func (s *Server) handleAdminCreateUser(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Role     string `json:"role"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid json")
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if req.Role == "" {
		req.Role = "viewer"
	}
	if !usernameRe.MatchString(req.Username) {
		writeErr(w, http.StatusBadRequest, "bad_username", "用户名需为 3~32 位字母、数字、下划线、点或连字符")
		return
	}
	if !validRole(req.Role) {
		writeErr(w, http.StatusBadRequest, "bad_role", "角色只能是 admin 或 viewer")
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
	if existing, _ := s.st.GetUserByUsername(req.Username); existing != nil {
		writeErr(w, http.StatusConflict, "exists", "用户名已存在")
		return
	}
	user, err := s.st.CreateUser(req.Username, hash, req.Role)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.audit(r, principalFrom(r), "user.create", user.Username, "创建账号，角色："+user.Role, "ok")
	writeJSON(w, http.StatusCreated, map[string]any{"user": user})
}

func (s *Server) handleAdminUpdateUser(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	id, ok := parseIDPath(r, "id")
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid user id")
		return
	}
	target, err := s.st.GetUserByID(id)
	if err != nil || target == nil {
		writeErr(w, http.StatusNotFound, "not_found", "user not found")
		return
	}
	var req struct {
		Role     *string `json:"role"`
		Disabled *bool   `json:"disabled"`
		Password *string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid json")
		return
	}
	p := principalFrom(r)
	// 防止把最后一个可用管理员降级/禁用/改密码锁死
	demoting := req.Role != nil && *req.Role != "admin"
	if req.Role != nil && !validRole(*req.Role) {
		writeErr(w, http.StatusBadRequest, "bad_role", "角色只能是 admin 或 viewer")
		return
	}
	disabling := req.Disabled != nil && *req.Disabled
	losingAdmin := target.Role == "admin" && !target.Disabled && (demoting || disabling || (req.Role != nil && *req.Role != "admin"))
	if losingAdmin {
		if n, _ := s.st.CountEnabledAdmins(); n <= 1 {
			writeErr(w, http.StatusConflict, "last_admin", "不能禁用或降级最后一个可用管理员")
			return
		}
	}
	if req.Role != nil && *req.Role != target.Role {
		if err := s.st.SetUserRole(id, *req.Role); err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
	}
	if req.Disabled != nil && *req.Disabled != target.Disabled {
		if p != nil && p.User != nil && p.User.ID == id && *req.Disabled {
			writeErr(w, http.StatusConflict, "self", "不能禁用当前登录的账号")
			return
		}
		if err := s.st.SetUserDisabled(id, *req.Disabled); err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		if *req.Disabled {
			_ = s.st.DeleteUserSessions(id, "")
		}
	}
	if req.Password != nil && *req.Password != "" {
		if err := auth.ValidatePassword(*req.Password, target.Username); err != nil {
			writeErr(w, http.StatusBadRequest, "weak_password", err.Error())
			return
		}
		hash, err := auth.HashPassword(*req.Password)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		if err := s.st.SetUserPassword(id, hash); err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		except := ""
		if p != nil && p.User != nil && p.User.ID == id && p.Session != nil {
			except = p.Session.ID
		}
		_ = s.st.DeleteUserSessions(id, except)
	}
	s.audit(r, p, "user.update", target.Username, "更新账号设置", "ok")
	updated, _ := s.st.GetUserByID(id)
	writeJSON(w, http.StatusOK, map[string]any{"user": updated})
}

func (s *Server) handleAdminDeleteUser(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	id, ok := parseIDPath(r, "id")
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid user id")
		return
	}
	target, err := s.st.GetUserByID(id)
	if err != nil || target == nil {
		writeErr(w, http.StatusNotFound, "not_found", "user not found")
		return
	}
	p := principalFrom(r)
	if p != nil && p.User != nil && p.User.ID == id {
		writeErr(w, http.StatusConflict, "self", "不能删除当前登录的账号")
		return
	}
	if target.Role == "admin" && !target.Disabled {
		if n, _ := s.st.CountEnabledAdmins(); n <= 1 {
			writeErr(w, http.StatusConflict, "last_admin", "不能删除最后一个可用管理员")
			return
		}
	}
	if err := s.st.DeleteUser(id); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.audit(r, p, "user.delete", target.Username, "删除账号及其会话", "ok")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------- 会话 ----------

func (s *Server) handleAdminSessions(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	list, err := s.st.ListSessions()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	cur := ""
	if p := principalFrom(r); p != nil && p.Session != nil {
		cur = p.Session.ID
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": list, "current": cur})
}

func (s *Server) handleAdminDeleteSession(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	id := r.PathValue("id")
	if id == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "missing session id")
		return
	}
	if err := s.st.DeleteSession(id); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if p := principalFrom(r); p != nil && p.Session != nil && p.Session.ID == id {
		s.clearSessionCookie(w, r)
	}
	s.audit(r, principalFrom(r), "session.revoke", id, "吊销登录会话", "ok")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------- 审计 ----------

func (s *Server) handleAdminAudit(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	items, total, err := s.st.ListAudit(limit, offset, r.URL.Query().Get("action"), r.URL.Query().Get("username"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total})
}

// ---------- 设置 ----------

func (s *Server) handleAdminGetSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"settings": s.settings.Get(),
		"defaults": jobs.DefaultSettings(),
		"system":   s.systemInfo(),
	})
}

func (s *Server) handleAdminPutSettings(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	var in jobs.Settings
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid json")
		return
	}
	if in.MaxAttempts < 0 || in.MaxAttempts > 1000 {
		writeErr(w, http.StatusBadRequest, "bad_setting", "最大重试次数需在 0~1000 之间（0 = 不设上限）")
		return
	}
	if in.RetryBaseSeconds < 1 || in.RetryBaseSeconds > 86400 {
		writeErr(w, http.StatusBadRequest, "bad_setting", "退避起点需在 1~86400 秒之间")
		return
	}
	if in.RetryMaxSeconds < in.RetryBaseSeconds || in.RetryMaxSeconds > 86400 {
		writeErr(w, http.StatusBadRequest, "bad_setting", "退避封顶需不小于起点且不超过 86400 秒")
		return
	}
	if in.DownloadConcurrency < 1 || in.DownloadConcurrency > 32 {
		writeErr(w, http.StatusBadRequest, "bad_setting", "下载并发需在 1~32 之间")
		return
	}
	if in.MaxLibraryBytes < 0 {
		writeErr(w, http.StatusBadRequest, "bad_setting", "库容量上限不能为负数")
		return
	}
	saved := s.settings.Set(in)
	if err := s.st.PutSetting("runtime_settings", saved); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.audit(r, principalFrom(r), "settings.update", "runtime_settings",
		fmt.Sprintf("maxAttempts=%d base=%ds max=%ds concurrency=%d autoDownload=%v maxLibraryBytes=%d",
			saved.MaxAttempts, saved.RetryBaseSeconds, saved.RetryMaxSeconds, saved.DownloadConcurrency,
			saved.AutoDownloadFavorites, saved.MaxLibraryBytes), "ok")
	writeJSON(w, http.StatusOK, map[string]any{"settings": saved, "ok": true})
}

// ---------- 系统 ----------

func (s *Server) handleAdminSystem(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"system":   s.systemInfo(),
		"settings": s.settings.Get(),
		"runtime": map[string]any{
			"goroutines": runtime.NumGoroutine(),
			"gomaxprocs": runtime.GOMAXPROCS(0),
		},
	})
}

var _ = model.JobPending
