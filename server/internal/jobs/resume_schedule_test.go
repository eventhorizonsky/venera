package jobs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eventhorizonsky/venera/server/internal/model"
)

func TestRetryPolicyExponentialBackoffWithCap(t *testing.T) {
	p := RetryPolicy{Base: 2 * time.Second, Max: 30 * time.Second, Jitter: 0.2}
	want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second}
	for i, w := range want {
		if got := p.Delay(i + 1); got != w {
			t.Errorf("Delay(%d) = %v, want %v", i+1, got, w)
		}
	}
	for i := 0; i < 50; i++ {
		d := p.NextDelay(3)
		if d < 6400*time.Millisecond || d > 9600*time.Millisecond {
			t.Fatalf("jittered delay out of range: %v", d)
		}
	}
	// 设置转策略
	s := DefaultSettings()
	s.RetryBaseSeconds = 5
	s.RetryMaxSeconds = 120
	s.MaxAttempts = 7
	sp := s.Policy()
	if sp.Base != 5*time.Second || sp.Max != 120*time.Second || sp.MaxAttempts != 7 {
		t.Fatalf("unexpected policy: %+v", sp)
	}
	if got := sp.Delay(2); got != 10*time.Second {
		t.Fatalf("Delay(2)=%v", got)
	}
}

func TestSchedulerHonoursNextRetryAt(t *testing.T) {
	st := newTestStore(t)
	id, err := st.CreateJobEx(&model.Job{Source: "s", ComicID: "c", Title: "t", Origin: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	j, err := st.ClaimNextJobEx(time.Now())
	if err != nil || j == nil || j.ID != id {
		t.Fatalf("claim: %v %+v", err, j)
	}
	if j.Status != model.JobRunning {
		t.Fatalf("status = %s", j.Status)
	}
	n, err := st.ScheduleJobRetry(id, "read tcp: i/o timeout", time.Hour, "")
	if err != nil || n != 1 {
		t.Fatalf("schedule: n=%d err=%v", n, err)
	}
	got, _ := st.GetJobEx(id)
	if got.Status != model.JobPending || got.Attempts != 1 || got.NextRetryAt == nil {
		t.Fatalf("scheduled job = %+v", got)
	}
	if !got.NextRetryAt.After(time.Now().Add(30 * time.Minute)) {
		t.Fatalf("next retry too early: %v", got.NextRetryAt)
	}
	if j2, _ := st.ClaimNextJobEx(time.Now()); j2 != nil {
		t.Fatal("scheduled job must not be claimable before next_retry_at")
	}
	j2, err := st.ClaimNextJobEx(time.Now().Add(2 * time.Hour))
	if err != nil || j2 == nil || j2.ID != id {
		t.Fatalf("job should be claimable after next_retry_at: %v %+v", err, j2)
	}
	events, _ := st.ListJobEvents(id, 50)
	kinds := map[string]bool{}
	for _, e := range events {
		kinds[e.Kind] = true
	}
	for _, k := range []string{"queued", "started", "retry_scheduled"} {
		if !kinds[k] {
			t.Errorf("missing event kind %q in %v", k, kinds)
		}
	}
}

func TestDeferAndWakeJobs(t *testing.T) {
	st := newTestStore(t)
	id, _ := st.CreateJobEx(&model.Job{Source: "picacg", ComicID: "a", Title: "a"})
	if _, err := st.ClaimNextJobEx(time.Now()); err != nil {
		t.Fatal(err)
	}
	if n, err := st.DeferJobUntil(id, "waiting for credentials", time.Now().Add(time.Hour)); err != nil || n != 1 {
		t.Fatalf("defer n=%d err=%v", n, err)
	}
	got, _ := st.GetJobEx(id)
	if got.Status != model.JobPending || got.Attempts != 0 || got.Deferred != 1 {
		t.Fatalf("deferred job = %+v", got)
	}
	if j, _ := st.ClaimNextJobEx(time.Now()); j != nil {
		t.Fatal("deferred job must not be claimed before wake-up")
	}
	if n, err := st.WakeDeferredJobs("picacg"); err != nil || n != 1 {
		t.Fatalf("wake n=%d err=%v", n, err)
	}
	j, _ := st.ClaimNextJobEx(time.Now())
	if j == nil || j.ID != id {
		t.Fatal("woken job should be claimable immediately")
	}
}

func TestAuthFailedJobsAutoRequeueOnCredentials(t *testing.T) {
	st := newTestStore(t)
	id, _ := st.CreateJobEx(&model.Job{Source: "picacg", ComicID: "a", Title: "a"})
	if _, err := st.ClaimNextJobEx(time.Now()); err != nil {
		t.Fatal(err)
	}
	_ = st.UpdateJobState(id, model.JobFailed, 0, "", "load comic info: Error: Not logged in")
	if _, err := st.RequeueAuthFailedJobs("picacg"); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetJobEx(id)
	if got.Status != model.JobPending || got.Error != "" || got.Attempts != 0 || got.NextRetryAt != nil {
		t.Fatalf("auth-failed job should be requeued immediately: %+v", got)
	}
	// 其他源的失败任务不受影响
	other, _ := st.CreateJobEx(&model.Job{Source: "jm", ComicID: "b", Title: "b"})
	if _, err := st.ClaimNextJobEx(time.Now()); err != nil {
		t.Fatal(err)
	}
	_ = st.UpdateJobState(other, model.JobFailed, 0, "", "Error: Not logged in")
	_, _ = st.RequeueAuthFailedJobs("picacg")
	o, _ := st.GetJobEx(other)
	if o.Status != model.JobFailed {
		t.Fatalf("other source job should stay failed, got %s", o.Status)
	}
}

type resumeRunner struct {
	pages  []string
	detail *model.ComicDetail
}

func (r *resumeRunner) LoadDetail(string, string) (*model.ComicDetail, error) { return r.detail, nil }
func (r *resumeRunner) LoadEpisodes(string, string, string) ([]string, error) { return r.pages, nil }
func (r *resumeRunner) ImageConfigFor(string, string, string, string) (*ImageConfig, error) {
	return &ImageConfig{}, nil
}

func newResumeDetail() *model.ComicDetail {
	return &model.ComicDetail{
		Comic:    model.Comic{Source: "s", ID: "c", Title: "t"},
		Chapters: []model.Chapter{{ID: "1", Title: "第一章"}},
	}
}

// 临时故障自动退避重试；第二次执行只补失败的那一页，已完成的页直接复用。
func TestWorkerRetriesAndResumesOnlyMissingPages(t *testing.T) {
	st := newTestStore(t)
	pages := []string{"https://example.test/0.jpg", "https://example.test/1.jpg"}
	detail := newResumeDetail()
	run := &resumeRunner{pages: pages, detail: detail}
	dl := NewDownloader(st, run, 2)

	var mu sync.Mutex
	counts := map[string]int{}
	failPage1 := true
	dl.SetFetch(func(url string, _ map[string]string) ([]byte, error) {
		mu.Lock()
		counts[url]++
		fail := failPage1 && strings.HasSuffix(url, "/1.jpg")
		mu.Unlock()
		if fail {
			return nil, fmt.Errorf("image fetch: status 503")
		}
		return pngBytes(), nil
	})
	w := NewWorker(st, run, 1)
	w.SetDownloader(dl)
	id, _ := st.CreateJobEx(&model.Job{Source: "s", ComicID: "c", Title: "t", Origin: "manual"})
	job, err := st.ClaimNextJobEx(time.Now())
	if err != nil || job == nil {
		t.Fatalf("claim: %v", err)
	}
	w.runJob(0, job)

	got, _ := st.GetJobEx(id)
	if got.Status != model.JobPending || got.Attempts != 1 || got.NextRetryAt == nil {
		t.Fatalf("first run should schedule a retry, got %+v", got)
	}
	if got.Error == "" || !strings.Contains(got.Error, "status 503") {
		t.Fatalf("error should be persisted for the UI: %q", got.Error)
	}
	// 页级检查点：0 完成，1 失败
	checkpoints, _ := st.ListJobPages(id, "1")
	states := map[int]string{}
	for _, p := range checkpoints {
		states[p.Index] = p.State
	}
	if states[0] != "done" || states[1] != "failed" {
		t.Fatalf("unexpected page checkpoints: %v", states)
	}
	if counts[pages[0]] != 1 {
		t.Fatalf("page 0 fetched %d times, want 1", counts[pages[0]])
	}
	if counts[pages[1]] != 3 {
		t.Fatalf("page 1 quick retries = %d, want 3", counts[pages[1]])
	}

	// 第二次执行：把失败页恢复，验证只请求缺失页
	mu.Lock()
	failPage1 = false
	mu.Unlock()
	job2, err := st.ClaimNextJobEx(time.Now().Add(time.Hour))
	if err != nil || job2 == nil {
		t.Fatalf("second claim: %v %+v", err, job2)
	}
	w.runJob(0, job2)

	got, _ = st.GetJobEx(id)
	if got.Status != model.JobDone || got.Progress != 1 {
		t.Fatalf("second run should complete: %+v", got)
	}
	if counts[pages[0]] != 1 {
		t.Fatalf("completed page must not be downloaded again; page0 count=%d", counts[pages[0]])
	}
	if counts[pages[1]] != 4 {
		t.Fatalf("page1 count = %d, want 4 (3 failed + 1 success)", counts[pages[1]])
	}
	ch, err := st.GetCachedChapter("s", "c", "1")
	if err != nil || ch == nil || ch.PageCount != 2 {
		t.Fatalf("cached chapter = %+v err=%v", ch, err)
	}
	if left, _ := st.ListJobPages(id, ""); len(left) != 0 {
		t.Fatalf("checkpoints should be cleaned after completion, left %d", len(left))
	}
	events, _ := st.ListJobEvents(id, 100)
	kinds := map[string]bool{}
	for _, e := range events {
		kinds[e.Kind] = true
	}
	for _, k := range []string{"queued", "started", "chapter_failed", "retry_scheduled", "resume", "done"} {
		if !kinds[k] {
			t.Errorf("missing event %q; got %v", k, kinds)
		}
	}
}

func TestMaxAttemptsEndsInFailed(t *testing.T) {
	st := newTestStore(t)
	run := &resumeRunner{pages: []string{"https://example.test/0.jpg"}, detail: newResumeDetail()}
	settings := NewSettingsStore(DefaultSettings())
	s := settings.Get()
	s.MaxAttempts = 1
	settings.Set(s)
	dl := NewDownloader(st, run, 1)
	dl.SetSettingsStore(settings)
	dl.SetFetch(func(string, map[string]string) ([]byte, error) {
		return nil, fmt.Errorf("image fetch: status 503")
	})
	w := NewWorker(st, run, 1)
	w.SetDownloader(dl)
	w.SetSettingsStore(settings)
	id, _ := st.CreateJobEx(&model.Job{Source: "s", ComicID: "c", Title: "t"})
	j1, _ := st.ClaimNextJobEx(time.Now())
	w.runJob(0, j1)
	got, _ := st.GetJobEx(id)
	if got.Status != model.JobPending || got.Attempts != 1 {
		t.Fatalf("after first failure: %+v", got)
	}
	j2, _ := st.ClaimNextJobEx(time.Now().Add(time.Hour))
	if j2 == nil {
		t.Fatal("second run not claimable")
	}
	w.runJob(0, j2)
	got, _ = st.GetJobEx(id)
	if got.Status != model.JobFailed {
		t.Fatalf("after exhausting max attempts: status=%s err=%s", got.Status, got.Error)
	}
}

// 运行中暂停：取消当前请求、保留断点并落为 paused；恢复后只补剩余页。
func TestPauseInterruptsAndResumes(t *testing.T) {
	st := newTestStore(t)
	pages := []string{"https://example.test/0.jpg", "https://example.test/1.jpg"}
	detail := newResumeDetail()
	run := &resumeRunner{pages: pages, detail: detail}
	dl := NewDownloader(st, run, 1)

	var mu sync.Mutex
	counts := map[string]int{}
	blockSecond := true
	entered := make(chan struct{}, 1)
	dl.SetResumableFetch(func(ctx context.Context, url string, _ map[string]string, partPath string) (int64, error) {
		mu.Lock()
		counts[url]++
		block := blockSecond && strings.HasSuffix(url, "/1.jpg")
		mu.Unlock()
		if block {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return 0, ctx.Err()
		}
		data := pngBytes()
		if err := os.WriteFile(partPath, data, 0o644); err != nil {
			return 0, err
		}
		return int64(len(data)), nil
	})
	id, _ := st.CreateJobEx(&model.Job{Source: "s", ComicID: "c", Title: "t"})
	if _, err := st.ClaimNextJobEx(time.Now()); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- dl.RunJobContext(context.Background(), id, detail) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("second page fetch never started")
	}
	// 等第一页检查点落库（确保已完成的页确实被保存）
	deadline := time.Now().Add(3 * time.Second)
	for {
		if pagesDone, _ := st.ListJobPages(id, "1"); len(pagesDone) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("page 0 checkpoint not written before pause")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !dl.Interrupt(id, "pause") {
		t.Fatal("Interrupt returned false: job control not registered")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunJobContext after pause should return nil, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunJobContext did not stop after pause")
	}
	got, _ := st.GetJobEx(id)
	if got.Status != model.JobPaused {
		t.Fatalf("status = %s, want paused", got.Status)
	}
	if _, err := os.Stat(filepath.Join(dl.partialDir(id, "1"), "0.img")); err != nil {
		t.Fatalf("partial page should be kept for resume: %v", err)
	}
	// 恢复并重跑
	if ok, err := st.ResumeJobEx(id); err != nil || !ok {
		t.Fatalf("resume: ok=%v err=%v", ok, err)
	}
	j2, _ := st.ClaimNextJobEx(time.Now())
	if j2 == nil {
		t.Fatal("resumed job not claimable")
	}
	mu.Lock()
	blockSecond = false
	mu.Unlock()
	if err := dl.RunJobContext(context.Background(), id, detail); err != nil {
		t.Fatalf("resume run failed: %v", err)
	}
	got, _ = st.GetJobEx(id)
	if got.Status != model.JobDone {
		t.Fatalf("final status = %s, want done", got.Status)
	}
	if counts[pages[0]] != 1 {
		t.Fatalf("page 0 should be reused after pause; fetched %d times", counts[pages[0]])
	}
	if counts[pages[1]] != 2 {
		t.Fatalf("page 1 should be attempted twice (interrupted + success), got %d", counts[pages[1]])
	}
}

// 运行中取消：立即打断、清理断点并落为 cancelled。
func TestCancelInterruptsAndCleansPartials(t *testing.T) {
	st := newTestStore(t)
	detail := newResumeDetail()
	run := &resumeRunner{pages: []string{"https://example.test/0.jpg"}, detail: detail}
	dl := NewDownloader(st, run, 1)
	entered := make(chan struct{}, 1)
	dl.SetResumableFetch(func(ctx context.Context, _ string, _ map[string]string, _ string) (int64, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return 0, ctx.Err()
	})
	id, _ := st.CreateJobEx(&model.Job{Source: "s", ComicID: "c", Title: "t"})
	if _, err := st.ClaimNextJobEx(time.Now()); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- dl.RunJobContext(context.Background(), id, detail) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("fetch never started")
	}
	dl.Interrupt(id, "cancel")
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunJobContext did not stop after cancel")
	}
	got, _ := st.GetJobEx(id)
	if got.Status != model.JobCancelled {
		t.Fatalf("status = %s, want cancelled", got.Status)
	}
	if _, err := os.Stat(dl.partialDir(id, "1")); !os.IsNotExist(err) {
		t.Fatalf("partial dir should be removed on cancel, stat err=%v", err)
	}
}

var _ = atomic.LoadInt32
