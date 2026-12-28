package jobs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/eventhorizonsky/venera/server/internal/model"
)

// SetSettingsStore 注入共享的运行时设置。
func (w *Worker) SetSettingsStore(s *SettingsStore) {
	if s != nil {
		w.settings = s
	}
}

// Settings 返回当前生效的运行时设置。
func (w *Worker) Settings() Settings {
	if w.settings == nil {
		return DefaultSettings()
	}
	return w.settings.Get()
}

// runJob 执行一个已领取的任务，并负责：
//   - 缺凭证 → 推迟（不消耗重试次数），凭证同步后自动唤醒；
//   - 临时故障 → 指数退避 + 抖动自动重试（默认无上限，直到完成）；
//   - 永久错误 / 达到重试上限 → failed（凭证更新时登录类失败会自动复活）；
//   - 暂停/取消 → 由下载器落状态，不触发重试。
func (w *Worker) runJob(workerID int, job *model.Job) {
	if w.dl == nil {
		_ = w.st.UpdateJobState(job.ID, model.JobFailed, 0, "", "no downloader configured")
		w.st.AddJobEvent(job.ID, "error", "failed", "未配置下载器", 0)
		return
	}
	settings := w.Settings()
	ctx := w.ctx
	if ctx == nil {
		ctx = context.Background()
	}

	// 库容量软上限：达到上限时推迟而不是失败，腾出空间后自动继续。
	if settings.MaxLibraryBytes > 0 {
		if used, err := w.st.LibraryBytes(); err == nil && used >= settings.MaxLibraryBytes {
			reason := fmt.Sprintf("库容量达到上限（%s），5 分钟后自动重试", fmtBytesShort(settings.MaxLibraryBytes))
			if n, derr := w.st.DeferJobUntil(job.ID, reason, time.Now().Add(5*time.Minute)); derr == nil && n > 0 {
				w.logf("job %d deferred: %s", job.ID, reason)
				return
			}
		}
	}

	detail, err := w.run.LoadDetail(job.Source, job.ComicID)
	if err != nil {
		msg := fmt.Sprintf("load comic info: %v", err)
		if isAuthError(msg) && !w.st.SourceCredentialsKnown(job.Source) {
			if n, derr := w.st.DeferJobUntil(job.ID, "waiting for client credentials", time.Now().Add(time.Hour)); derr == nil && n > 0 {
				w.logf("job %d deferred: source %q has no credentials synced yet (%s)", job.ID, job.Source, msg)
				return
			}
		}
		if isRetriableForJob(msg) {
			if delay, ok := w.retryDelay(job, settings); ok {
				if n, rerr := w.st.ScheduleJobRetry(job.ID, msg, delay,
					fmt.Sprintf("加载漫画信息失败，%s后自动重试", humanDuration(delay))); rerr == nil && n > 0 {
					w.logf("job %d retry %d scheduled in %s: %s", job.ID, job.Attempts+1, delay, msg)
					return
				}
			}
		}
		w.failJob(job.ID, msg)
		return
	}
	if detail == nil {
		w.failJob(job.ID, "source returned empty comic detail")
		return
	}
	if job.Title == "" {
		job.Title = detail.Title
	}

	if err := w.dl.RunJobContext(ctx, job.ID, detail); err != nil {
		// 暂停/取消/中断由下载器落状态并返回 nil；这里只处理真实失败。
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			if cur, gerr := w.st.GetJobEx(job.ID); gerr == nil && cur != nil &&
				(cur.Status == model.JobPaused || cur.Status == model.JobCancelled || cur.Status == model.JobPending) {
				return
			}
		}
		msg := err.Error()
		// 再次确认任务没有被用户暂停/取消（避免把已暂停任务重新调度）。
		if cur, gerr := w.st.GetJobEx(job.ID); gerr == nil && cur != nil {
			if cur.Status == model.JobPaused || cur.Status == model.JobCancelled {
				return
			}
			job.Attempts = cur.Attempts
		}
		if isRetriableForJob(msg) {
			if delay, ok := w.retryDelay(job, settings); ok {
				if n, rerr := w.st.ScheduleJobRetry(job.ID, msg, delay,
					fmt.Sprintf("下载未完成，%s后自动续传", humanDuration(delay))); rerr == nil && n > 0 {
					w.logf("job %d retry %d scheduled in %s: %s", job.ID, job.Attempts+1, delay, msg)
					return
				}
			}
		}
		w.failJob(job.ID, msg)
		return
	}
	w.logf("job %d done", job.ID)
}

// isRetriableForJob 在通用错误分类之上补充"可由源运行时自愈"的临时状态：
// 动态域名列表刷新失败（发布页抖动/代理未就绪）时，源会报
// "Selected domain is unavailable"。下一次执行时 Manager 会重新尝试自愈，
// 因此任务应进入退避重试，而不是直接判死等待用户手动点重试。
func isRetriableForJob(msg string) bool {
	if isRetriableError(msg) {
		return true
	}
	return strings.Contains(msg, "Selected domain is unavailable")
}

// retryDelay 根据任务与全局策略计算下一次退避时长。
// 返回 ok=false 表示已达到最大重试次数（或错误是永久性的，由调用方处理）。
func (w *Worker) retryDelay(job *model.Job, settings Settings) (time.Duration, bool) {
	policy := settings.Policy()
	if job.MaxAttempts > 0 {
		policy.MaxAttempts = job.MaxAttempts
	}
	if policy.MaxAttempts > 0 && job.Attempts >= policy.MaxAttempts {
		return 0, false
	}
	return policy.NextDelay(job.Attempts + 1), true
}

func (w *Worker) failJob(id int64, msg string) {
	prog := 0.0
	if cur, err := w.st.GetJobEx(id); err == nil && cur != nil {
		prog = cur.Progress
	}
	w.logf("job %d failed: %s", id, msg)
	_ = w.st.UpdateJobState(id, model.JobFailed, prog, "", msg)
	w.st.AddJobEvent(id, "error", "failed", "任务失败："+msg, 0)
}
