package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/eventhorizonsky/venera/server/internal/model"
)

// 本文件是任务引擎的新一代持久化实现：
//   - 调度：next_retry_at 退避重试、领取时只取到期任务；
//   - 控制：pause_requested / cancel_requested，运行中可即时打断；
//   - 观测：job_events 事件流 + 进度检查点（bytes/pages）；
//   - 断点续传：job_pages 页级检查点。
//
// store_queries.go 中的旧方法保留给历史调用方与既有测试；worker、
// downloader 与新版管理 API 全部走本文件的 Ex 方法。

// JobEvent 是任务生命周期事件（入队、开始、退避、暂停、完成、失败……）。
type JobEvent struct {
	ID      int64     `json:"id"`
	JobID   int64     `json:"jobId"`
	At      time.Time `json:"at"`
	Level   string    `json:"level"` // info | warn | error
	Kind    string    `json:"kind"`
	Message string    `json:"message"`
	Attempt int       `json:"attempt,omitempty"`
}

// JobPage 是单页的断点续传检查点。
type JobPage struct {
	JobID        int64     `json:"jobId"`
	ChapterID    string    `json:"chapterId"`
	Index        int       `json:"index"`
	URL          string    `json:"url,omitempty"`
	State        string    `json:"state"` // pending | done | failed
	Bytes        int64     `json:"bytes"`
	Total        int64     `json:"total"`
	ETag         string    `json:"etag,omitempty"`
	LastModified string    `json:"lastModified,omitempty"`
	Attempts     int       `json:"attempts"`
	Error        string    `json:"error,omitempty"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

// AddJobEvent 追加一条任务事件。失败时静默忽略：事件是观测数据，
// 绝不能因为它写失败而中断下载。
func (s *Store) AddJobEvent(jobID int64, level, kind, message string, attempt int) {
	if jobID <= 0 {
		return
	}
	_, _ = s.db.Exec(
		`INSERT INTO job_events(job_id, at, level, kind, message, attempt) VALUES (?, ?, ?, ?, ?, ?)`,
		jobID, time.Now().UnixMilli(), level, kind, message, attempt)
	// 每个任务最多保留 300 条事件，避免长跑任务无限膨胀。
	_, _ = s.db.Exec(`DELETE FROM job_events WHERE job_id = ? AND id <=
		(SELECT id FROM job_events WHERE job_id = ? ORDER BY id DESC LIMIT 1 OFFSET 300)`, jobID, jobID)
}

// ListJobEvents 返回某任务最近的事件（时间正序，最多 limit 条）。
func (s *Store) ListJobEvents(jobID int64, limit int) ([]JobEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.Query(
		`SELECT id, job_id, at, COALESCE(level,''), COALESCE(kind,''), COALESCE(message,''), COALESCE(attempt,0)
		 FROM (SELECT * FROM job_events WHERE job_id = ? ORDER BY id DESC LIMIT ?)
		 ORDER BY id ASC`, jobID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []JobEvent{}
	for rows.Next() {
		var e JobEvent
		var at int64
		if err := rows.Scan(&e.ID, &e.JobID, &at, &e.Level, &e.Kind, &e.Message, &e.Attempt); err != nil {
			return nil, err
		}
		e.At = time.UnixMilli(at)
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---------- 任务读取 ----------

const jobExColumns = `id, source, comic_id, COALESCE(title,''), COALESCE(chapters,''), status, COALESCE(progress,0),
	COALESCE(message,''), COALESCE(error,''), COALESCE(origin,''), COALESCE(created_at,0), COALESCE(updated_at,0),
	COALESCE(attempts,0), COALESCE(priority,0), COALESCE(next_retry_at,0), COALESCE(max_attempts,0),
	COALESCE(started_at,0), COALESCE(finished_at,0), COALESCE(bytes_done,0), COALESCE(bytes_total,0),
	COALESCE(pages_done,0), COALESCE(pages_total,0), COALESCE(current_chapter,''),
	COALESCE(pause_requested,0), COALESCE(cancel_requested,0), COALESCE(last_error_at,0), COALESCE(deferred,0)`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanJobEx(sc rowScanner) (*model.Job, error) {
	var j model.Job
	var title, chapters, message, errMsg, origin, currentChapter string
	var created, updated, attempts, priority, nextRetry, maxAttempts, started, finished int64
	var bytesDone, bytesTotal int64
	var pagesDone, pagesTotal int
	var pauseReq, cancelReq, deferred int
	var lastErrAt int64
	err := sc.Scan(&j.ID, &j.Source, &j.ComicID, &title, &chapters, &j.Status, &j.Progress,
		&message, &errMsg, &origin, &created, &updated, &attempts, &priority, &nextRetry, &maxAttempts,
		&started, &finished, &bytesDone, &bytesTotal, &pagesDone, &pagesTotal, &currentChapter,
		&pauseReq, &cancelReq, &lastErrAt, &deferred)
	if err != nil {
		return nil, err
	}
	j.Title = title
	j.Message = message
	j.Error = errMsg
	j.Origin = origin
	j.Attempts = int(attempts)
	j.Priority = int(priority)
	j.MaxAttempts = int(maxAttempts)
	j.BytesDone = bytesDone
	j.BytesTotal = bytesTotal
	j.PagesDone = pagesDone
	j.PagesTotal = pagesTotal
	j.CurrentChapter = currentChapter
	j.PauseRequested = pauseReq != 0
	j.CancelRequested = cancelReq != 0
	j.Deferred = int(deferred)
	j.CreatedAt = time.UnixMilli(created)
	j.UpdatedAt = time.UnixMilli(updated)
	if nextRetry > 0 {
		t := time.UnixMilli(nextRetry)
		j.NextRetryAt = &t
	}
	if started > 0 {
		t := time.UnixMilli(started)
		j.StartedAt = &t
	}
	if finished > 0 {
		t := time.UnixMilli(finished)
		j.FinishedAt = &t
	}
	if lastErrAt > 0 {
		t := time.UnixMilli(lastErrAt)
		j.LastErrorAt = &t
	}
	_ = json.Unmarshal([]byte(chapters), &j.Chapters)
	return &j, nil
}

// GetJobEx 读取包含调度/续传字段的完整任务。
func (s *Store) GetJobEx(id int64) (*model.Job, error) {
	j, err := scanJobEx(s.db.QueryRow(`SELECT `+jobExColumns+` FROM jobs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return j, err
}

// CreateJobEx 创建任务并记录入队事件。
func (s *Store) CreateJobEx(j *model.Job) (int64, error) {
	chapters, _ := json.Marshal(j.Chapters)
	now := time.Now()
	res, err := s.db.Exec(
		`INSERT INTO jobs(source, comic_id, title, chapters, status, progress, message, error, origin,
		                  max_attempts, priority, created_at, updated_at)
		 VALUES (?, ?, ?, ?, 'pending', 0, '', '', ?, ?, ?, ?, ?)`,
		j.Source, j.ComicID, j.Title, string(chapters), j.Origin, j.MaxAttempts, j.Priority,
		now.UnixMilli(), now.UnixMilli())
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	s.AddJobEvent(id, "info", "queued", fmt.Sprintf("任务入队（来源：%s，章节数：%d）", originLabel(j.Origin), len(j.Chapters)), 0)
	return id, nil
}

func originLabel(o string) string {
	switch o {
	case "manual":
		return "手动"
	case "favorite-sync":
		return "收藏自动同步"
	case "favorite-backfill":
		return "收藏补录"
	case "":
		return "未知"
	}
	return o
}

// ---------- 调度 ----------

// ClaimNextJobEx 原子领取一个已到期（next_retry_at <= now）的待执行任务。
func (s *Store) ClaimNextJobEx(now time.Time) (*model.Job, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	row := tx.QueryRow(`SELECT `+jobExColumns+` FROM jobs
		WHERE status = 'pending' AND COALESCE(next_retry_at, 0) <= ?
		ORDER BY COALESCE(priority, 0) DESC, COALESCE(next_retry_at, 0) ASC, id ASC LIMIT 1`,
		now.UnixMilli())
	j, err := scanJobEx(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	nowMs := now.UnixMilli()
	if _, err := tx.Exec(
		`UPDATE jobs SET status = 'running', updated_at = ?, started_at = ?, next_retry_at = 0,
		        error = '', message = 'starting', pause_requested = 0, cancel_requested = 0, finished_at = 0
		  WHERE id = ? AND status = 'pending'`, nowMs, nowMs, j.ID); err != nil {
		return nil, err
	}
	attempt := j.Attempts + 1
	if _, err := tx.Exec(
		`INSERT INTO job_events(job_id, at, level, kind, message, attempt) VALUES (?, ?, 'info', 'started', ?, ?)`,
		j.ID, nowMs, fmt.Sprintf("开始第 %d 次执行", attempt), attempt); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	j.Status = model.JobRunning
	j.Message = "starting"
	j.NextRetryAt = nil
	j.StartedAt = &now
	j.UpdatedAt = now
	return j, nil
}

// NextRetryTime 返回最近一个待执行任务的计划领取时间（用于面板倒计时）。
func (s *Store) NextRetryTime() (time.Time, bool) {
	var v sql.NullInt64
	_ = s.db.QueryRow(`SELECT MIN(next_retry_at) FROM jobs
		WHERE status = 'pending' AND COALESCE(next_retry_at, 0) > ?`, time.Now().UnixMilli()).Scan(&v)
	if !v.Valid || v.Int64 <= 0 {
		return time.Time{}, false
	}
	return time.UnixMilli(v.Int64), true
}

// UpdateJobState 更新任务状态与终态时间。终态/暂停会清掉 next_retry_at，
// 避免被调度器再次领取。
func (s *Store) UpdateJobState(id int64, status model.JobStatus, progress float64, message, errMsg string) error {
	now := time.Now().UnixMilli()
	terminal := status == model.JobDone || status == model.JobFailed || status == model.JobCancelled
	_, err := s.db.Exec(
		`UPDATE jobs SET status = ?, progress = ?, message = ?, error = ?, updated_at = ?,
		        finished_at = CASE WHEN ? THEN ? ELSE finished_at END,
		        next_retry_at = CASE WHEN ? OR ? = 'paused' THEN 0 ELSE next_retry_at END,
		        pause_requested = CASE WHEN ? = 'paused' THEN 0 ELSE pause_requested END,
		        cancel_requested = CASE WHEN ? OR ? = 'pending' THEN 0 ELSE cancel_requested END
		  WHERE id = ?`,
		string(status), progress, message, errMsg, now,
		terminal, now, terminal, string(status), string(status), terminal, string(status), id)
	if err == nil && OnJobProgress != nil {
		OnJobProgress(id, progress, message)
	}
	return err
}

// UpdateJobProgress 写入高频进度检查点（仅运行中的任务生效）。
func (s *Store) UpdateJobProgress(id int64, progress float64, message string, bytesDone, bytesTotal int64, pagesDone, pagesTotal int, chapter string) error {
	res, err := s.db.Exec(
		`UPDATE jobs SET progress = ?, message = ?, bytes_done = ?, bytes_total = ?, pages_done = ?,
		        pages_total = ?, current_chapter = ?, updated_at = ?
		  WHERE id = ? AND status IN ('running','pending')`,
		progress, message, bytesDone, bytesTotal, pagesDone, pagesTotal, chapter, time.Now().UnixMilli(), id)
	if err == nil && OnJobProgress != nil {
		if n, _ := res.RowsAffected(); n > 0 {
			OnJobProgress(id, progress, message)
		}
	}
	return err
}

// ScheduleJobRetry 把运行中的任务放回队列并设置退避时间。
func (s *Store) ScheduleJobRetry(id int64, lastErr string, delay time.Duration, message string) (int64, error) {
	now := time.Now()
	next := now.Add(delay)
	if message == "" {
		message = fmt.Sprintf("将在 %s 后自动重试", humanDuration(delay))
	}
	res, err := s.db.Exec(
		`UPDATE jobs SET status = 'pending', attempts = COALESCE(attempts, 0) + 1, error = ?, message = ?,
		        next_retry_at = ?, updated_at = ?, last_error_at = ?, pause_requested = 0,
		        cancel_requested = 0, finished_at = 0
		  WHERE id = ? AND status = 'running'`,
		lastErr, message, next.UnixMilli(), now.UnixMilli(), now.UnixMilli(), id)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		reason := lastErr
		if len(reason) > 180 {
			reason = reason[:180] + "…"
		}
		s.AddJobEvent(id, "warn", "retry_scheduled",
			fmt.Sprintf("%s；原因：%s；下次重试 %s（+%s）", message, reason, next.Format("15:04:05"), humanDuration(delay)), 0)
	}
	return n, nil
}

func humanDuration(d time.Duration) string {
	if d < time.Second {
		return "立即"
	}
	if d < time.Minute {
		return fmt.Sprintf("%d 秒", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%d 分钟", int(d.Minutes()))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%.1f 小时", d.Hours())
	}
	return fmt.Sprintf("%.1f 天", d.Hours()/24)
}

// RequeueStaleJobsEx 启动时把上次进程中断的 running 任务放回队列（不消耗重试次数）。
func (s *Store) RequeueStaleJobsEx() (int64, error) {
	rows, err := s.db.Query(`SELECT id FROM jobs WHERE status = 'running'`)
	if err != nil {
		return 0, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	now := time.Now().UnixMilli()
	res, err := s.db.Exec(
		`UPDATE jobs SET status = 'pending', message = '服务重启，任务自动恢复', next_retry_at = 0,
		        pause_requested = 0, cancel_requested = 0, updated_at = ?, finished_at = 0
		  WHERE status = 'running'`, now)
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		s.AddJobEvent(id, "info", "requeued", "服务重启后自动恢复任务（已下载的页会被复用）", 0)
	}
	return res.RowsAffected()
}

// DeferJobUntil 把任务推迟到指定时间（不消耗 attempts，不记错误）。
func (s *Store) DeferJobUntil(id int64, reason string, until time.Time) (int64, error) {
	res, err := s.db.Exec(
		`UPDATE jobs SET status = 'pending', deferred = COALESCE(deferred, 0) + 1, error = '',
		        message = 'deferred: ' || ?, next_retry_at = ?, updated_at = ?, pause_requested = 0,
		        cancel_requested = 0, finished_at = 0
		  WHERE id = ? AND status = 'running'`,
		reason, until.UnixMilli(), time.Now().UnixMilli(), id)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		s.AddJobEvent(id, "info", "deferred", "任务推迟："+reason+"（凭证同步后会自动唤醒）", 0)
	}
	return n, nil
}

// WakeDeferredJobs 凭证到达后立即唤醒因缺凭证而推迟的任务。
func (s *Store) WakeDeferredJobs(sourceKey string) (int64, error) {
	q := `UPDATE jobs SET status = 'pending', next_retry_at = 0, message = 'credentials synced',
	             updated_at = ?
	      WHERE status = 'pending' AND COALESCE(deferred, 0) > 0`
	args := []any{time.Now().UnixMilli()}
	if sourceKey != "" {
		q += ` AND source = ?`
		args = append(args, sourceKey)
	}
	res, err := s.db.Exec(q, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		s.AddJobEvent(0, "info", "wake", "", 0)
	}
	return n, nil
}

// RequeueAuthFailedJobs 凭证更新后，把该源因登录态失败的任务自动重新排队。
// 这样用户只需在 App 里重新登录并同步，NAS 端无需手动点重试。
func (s *Store) RequeueAuthFailedJobs(sourceKey string) (int64, error) {
	patterns := []string{
		"%Not logged in%", "%not logged in%", "%not login%", "%invalid login%",
		"%login required%", "%unauthorized%", "%Invalid status code: 302%",
		"%Invalid Status Code 302%", "%Invalid status code: 401%", "%Invalid status code: 403%",
		"%Invalid Status Code 401%", "%Invalid Status Code 403%", "%permission%",
	}
	var conds []string
	var args []any
	args = append(args, time.Now().UnixMilli())
	if sourceKey != "" {
		conds = append(conds, "source = ?")
	}
	var errConds []string
	for _, p := range patterns {
		errConds = append(errConds, "error LIKE ?")
		args = append(args, p)
	}
	q := `UPDATE jobs SET status = 'pending', progress = 0, attempts = 0, next_retry_at = 0,
	             error = '', message = 'credentials synced, retrying', finished_at = 0,
	             pause_requested = 0, cancel_requested = 0, updated_at = ?
	      WHERE status = 'failed' AND (` + strings.Join(errConds, " OR ") + `)`
	if len(conds) > 0 {
		q += ` AND ` + strings.Join(conds, " AND ")
		args = append(args, sourceKey)
	}
	res, err := s.db.Exec(q, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ---------- 控制 ----------

// PauseJobEx 暂停任务。pending 立即暂停；running 置 pause_requested，
// 下载器会取消当前网络请求并落回 paused（已下载页保留）。
func (s *Store) PauseJobEx(id int64) (string, error) {
	now := time.Now().UnixMilli()
	res, err := s.db.Exec(
		`UPDATE jobs SET status = 'paused', message = 'paused by user', pause_requested = 0,
		        next_retry_at = 0, updated_at = ?
		  WHERE id = ? AND status IN ('pending','paused')`, now, id)
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		s.AddJobEvent(id, "info", "paused", "任务已暂停", 0)
		return "paused", nil
	}
	res, err = s.db.Exec(
		`UPDATE jobs SET pause_requested = 1, message = 'pause requested', updated_at = ?
		  WHERE id = ? AND status = 'running'`, now, id)
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		s.AddJobEvent(id, "info", "pause_requested", "正在暂停（等待当前请求收尾）", 0)
		return "pause-requested", nil
	}
	return "", nil
}

// MarkJobPaused 由下载器在响应暂停请求后调用。
func (s *Store) MarkJobPaused(id int64) error {
	now := time.Now().UnixMilli()
	_, err := s.db.Exec(
		`UPDATE jobs SET status = 'paused', message = 'paused by user（进度已保存，可继续）',
		        next_retry_at = 0, pause_requested = 0, updated_at = ?
		  WHERE id = ?`, now, id)
	if err == nil {
		s.AddJobEvent(id, "info", "paused", "任务已暂停，断点已保存", 0)
	}
	return err
}

// ResumeJobEx 恢复暂停的任务（立即可领取）。
func (s *Store) ResumeJobEx(id int64) (bool, error) {
	res, err := s.db.Exec(
		`UPDATE jobs SET status = 'pending', message = 'resumed', next_retry_at = 0,
		        pause_requested = 0, cancel_requested = 0, finished_at = 0, updated_at = ?
		  WHERE id = ? AND status = 'paused'`, time.Now().UnixMilli(), id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		s.AddJobEvent(id, "info", "resumed", "任务已恢复", 0)
	}
	return n > 0, nil
}

// CancelJobEx 取消任务。运行中的任务置 cancel_requested 并由下载器打断；
// 返回 "cancelled" 或 "cancel-requested"。
func (s *Store) CancelJobEx(id int64) (string, error) {
	now := time.Now().UnixMilli()
	res, err := s.db.Exec(
		`UPDATE jobs SET status = 'cancelled', message = 'cancelled by user', next_retry_at = 0,
		        pause_requested = 0, cancel_requested = 0, finished_at = ?, updated_at = ?
		  WHERE id = ? AND status IN ('pending','paused')`, now, now, id)
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		s.AddJobEvent(id, "info", "cancelled", "任务已取消", 0)
		return "cancelled", nil
	}
	res, err = s.db.Exec(
		`UPDATE jobs SET cancel_requested = 1, message = 'cancel requested', updated_at = ?
		  WHERE id = ? AND status = 'running'`, now, id)
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		s.AddJobEvent(id, "info", "cancel_requested", "正在取消任务", 0)
		return "cancel-requested", nil
	}
	return "", nil
}

// MarkJobCancelled 由下载器在响应取消请求后调用。
func (s *Store) MarkJobCancelled(id int64) error {
	now := time.Now().UnixMilli()
	_, err := s.db.Exec(
		`UPDATE jobs SET status = 'cancelled', message = 'cancelled by user', next_retry_at = 0,
		        pause_requested = 0, cancel_requested = 0, finished_at = ?, updated_at = ?
		  WHERE id = ?`, now, now, id)
	if err == nil {
		s.AddJobEvent(id, "info", "cancelled", "任务已取消", 0)
	}
	return err
}

// SetJobPriorityEx 设置任务优先级（仅 pending/paused）。
func (s *Store) SetJobPriorityEx(id int64, priority int) (bool, error) {
	res, err := s.db.Exec(
		`UPDATE jobs SET priority = ?, updated_at = ? WHERE id = ? AND status IN ('pending','paused')`,
		priority, time.Now().UnixMilli(), id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// RetryJobEx 手动重试失败/取消的任务：清零重试计数并立即可领。
func (s *Store) RetryJobEx(id int64) (bool, error) {
	res, err := s.db.Exec(
		`UPDATE jobs SET status = 'pending', progress = 0, attempts = 0, message = 'retry',
		        error = '', next_retry_at = 0, pause_requested = 0, cancel_requested = 0,
		        finished_at = 0, updated_at = ?
		  WHERE id = ? AND status IN ('failed','cancelled')`, time.Now().UnixMilli(), id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		s.AddJobEvent(id, "info", "retry", "手动重新排队", 0)
	}
	return n > 0, nil
}

// RetryFailedJobsEx 批量重试失败任务（每本漫画只复活最新一条失败记录）。
func (s *Store) RetryFailedJobsEx(source string) (int64, error) {
	q := `UPDATE jobs SET status = 'pending', progress = 0, attempts = 0, message = 'retry',
	             error = '', next_retry_at = 0, pause_requested = 0, cancel_requested = 0,
	             finished_at = 0, updated_at = ?
	      WHERE status = 'failed'
	        AND id IN (SELECT MAX(id) FROM jobs WHERE status = 'failed' GROUP BY source, comic_id)`
	args := []any{time.Now().UnixMilli()}
	if source != "" {
		q += ` AND source = ?`
		args = append(args, source)
	}
	res, err := s.db.Exec(q, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// DeleteJobEx 删除任务记录及其事件/页检查点（不动库文件，运行中拒绝）。
func (s *Store) DeleteJobEx(id int64) (bool, error) {
	var status string
	err := s.db.QueryRow(`SELECT status FROM jobs WHERE id = ?`, id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if status == string(model.JobRunning) {
		return false, ErrJobRunning
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM job_events WHERE job_id = ?`, id); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`DELETE FROM job_pages WHERE job_id = ?`, id); err != nil {
		return false, err
	}
	res, err := tx.Exec(`DELETE FROM jobs WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return n > 0, nil
}

// DeleteFinishedJobsEx 清理终态任务并返回被删的 id（供调用方清理 partials 目录）。
func (s *Store) DeleteFinishedJobsEx(statuses []string) ([]int64, error) {
	allowed := map[string]bool{"done": true, "failed": true, "cancelled": true}
	picked := []string{}
	if len(statuses) == 0 {
		picked = []string{"done", "failed", "cancelled"}
	} else {
		for _, st := range statuses {
			if allowed[st] {
				picked = append(picked, st)
			}
		}
	}
	if len(picked) == 0 {
		return nil, nil
	}
	ph := strings.Repeat("?,", len(picked))
	ph = ph[:len(ph)-1]
	args := make([]any, len(picked))
	for i, v := range picked {
		args[i] = v
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id FROM jobs WHERE status IN (`+ph+`)`, args...)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		_, _ = tx.Exec(`DELETE FROM job_events WHERE job_id = ?`, id)
		_, _ = tx.Exec(`DELETE FROM job_pages WHERE job_id = ?`, id)
	}
	if _, err := tx.Exec(`DELETE FROM jobs WHERE status IN (`+ph+`)`, args...); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ids, nil
}

// ---------- 列表与统计 ----------

// JobFilter 是管理端任务列表的过滤条件。
type JobFilter struct {
	Status string
	Source string
	Query  string
	Origin string
	Sort   string
	Limit  int
	Offset int
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// ListJobsEx 返回带过滤/搜索/排序/分页的任务列表。
func (s *Store) ListJobsEx(f JobFilter) ([]model.Job, int, error) {
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 50
	}
	nowMs := time.Now().UnixMilli()
	var conds []string
	var args []any
	switch f.Status {
	case "":
	case "active":
		conds = append(conds, "status IN ('pending','running','paused')")
	case "scheduled":
		conds = append(conds, "status = 'pending' AND COALESCE(next_retry_at,0) > ?")
		args = append(args, nowMs)
	case "ready":
		conds = append(conds, "status = 'pending' AND COALESCE(next_retry_at,0) <= ?")
		args = append(args, nowMs)
	case "retrying":
		conds = append(conds, "attempts > 0 AND status IN ('pending','running')")
	default:
		conds = append(conds, "status = ?")
		args = append(args, f.Status)
	}
	if f.Source != "" {
		conds = append(conds, "source = ?")
		args = append(args, f.Source)
	}
	if f.Origin != "" {
		conds = append(conds, "origin = ?")
		args = append(args, f.Origin)
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		like := "%" + escapeLike(q) + "%"
		conds = append(conds, `(title LIKE ? ESCAPE '\' OR comic_id LIKE ? ESCAPE '\' OR source LIKE ? ESCAPE '\' OR CAST(id AS TEXT) = ?)`)
		args = append(args, like, like, like, q)
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}
	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM jobs`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	order := "COALESCE(priority,0) DESC, id DESC"
	switch f.Sort {
	case "id_asc":
		order = "id ASC"
	case "oldest":
		order = "COALESCE(priority,0) DESC, id ASC"
	case "updated":
		order = "updated_at DESC, id DESC"
	case "retry":
		order = "CASE WHEN COALESCE(next_retry_at,0) > 0 THEN 0 ELSE 1 END, next_retry_at ASC, id ASC"
	case "progress":
		order = "progress DESC, id DESC"
	}
	rows, err := s.db.Query(`SELECT `+jobExColumns+` FROM jobs`+where+` ORDER BY `+order+` LIMIT ? OFFSET ?`,
		append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []model.Job{}
	for rows.Next() {
		j, err := scanJobEx(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *j)
	}
	return out, total, rows.Err()
}

// JobCountsEx 返回各状态计数，其中 scheduled 是 pending 中尚未到重试时间的数量。
func (s *Store) JobCountsEx() (map[string]int, error) {
	nowMs := time.Now().UnixMilli()
	out := map[string]int{"pending": 0, "scheduled": 0, "running": 0, "paused": 0, "done": 0, "failed": 0, "cancelled": 0, "total": 0}
	rows, err := s.db.Query(`SELECT status, COUNT(*),
		SUM(CASE WHEN status = 'pending' AND COALESCE(next_retry_at,0) > ? THEN 1 ELSE 0 END)
		FROM jobs GROUP BY status`, nowMs)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var status string
		var n, scheduled int
		if err := rows.Scan(&status, &n, &scheduled); err != nil {
			return out, err
		}
		out[status] = n
		out["scheduled"] = scheduled
		out["total"] += n
	}
	return out, rows.Err()
}

// ---------- 页级断点 ----------

// UpsertJobPage 写入/更新一页的检查点。
func (s *Store) UpsertJobPage(p JobPage) error {
	_, err := s.db.Exec(
		`INSERT INTO job_pages(job_id, chapter_id, page_index, url, state, bytes, total, etag, last_modified, attempts, error, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(job_id, chapter_id, page_index) DO UPDATE SET
		   url = excluded.url, state = excluded.state, bytes = excluded.bytes, total = excluded.total,
		   etag = excluded.etag, last_modified = excluded.last_modified, attempts = excluded.attempts,
		   error = excluded.error, updated_at = excluded.updated_at`,
		p.JobID, p.ChapterID, p.Index, p.URL, p.State, p.Bytes, p.Total, p.ETag, p.LastModified,
		p.Attempts, p.Error, time.Now().UnixMilli())
	return err
}

// ListJobPages 返回某任务某章（chapterID 为空则全部）的页检查点。
func (s *Store) ListJobPages(jobID int64, chapterID string) ([]JobPage, error) {
	q := `SELECT job_id, chapter_id, page_index, COALESCE(url,''), state, COALESCE(bytes,0), COALESCE(total,0),
	             COALESCE(etag,''), COALESCE(last_modified,''), COALESCE(attempts,0), COALESCE(error,''), COALESCE(updated_at,0)
	      FROM job_pages WHERE job_id = ?`
	args := []any{jobID}
	if chapterID != "" {
		q += ` AND chapter_id = ?`
		args = append(args, chapterID)
	}
	q += ` ORDER BY chapter_id, page_index`
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []JobPage{}
	for rows.Next() {
		var p JobPage
		var updated int64
		if err := rows.Scan(&p.JobID, &p.ChapterID, &p.Index, &p.URL, &p.State, &p.Bytes, &p.Total,
			&p.ETag, &p.LastModified, &p.Attempts, &p.Error, &updated); err != nil {
			return nil, err
		}
		p.UpdatedAt = time.UnixMilli(updated)
		out = append(out, p)
	}
	return out, rows.Err()
}

// DeleteJobPages 删除某任务某章（chapterID 为空则全部）的页检查点。
func (s *Store) DeleteJobPages(jobID int64, chapterID string) error {
	if chapterID == "" {
		_, err := s.db.Exec(`DELETE FROM job_pages WHERE job_id = ?`, jobID)
		return err
	}
	_, err := s.db.Exec(`DELETE FROM job_pages WHERE job_id = ? AND chapter_id = ?`, jobID, chapterID)
	return err
}

// JobPageStats 汇总某任务已完成页数与字节数（用于恢复进度显示）。
func (s *Store) JobPageStats(jobID int64) (done int, bytes int64, err error) {
	err = s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(bytes),0) FROM job_pages
		WHERE job_id = ? AND state = 'done'`, jobID).Scan(&done, &bytes)
	return
}
