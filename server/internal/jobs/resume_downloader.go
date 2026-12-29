package jobs

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eventhorizonsky/venera/server/internal/model"
	"github.com/eventhorizonsky/venera/server/internal/store"
)

// ResumeFetchFunc 是可续传下载函数：把 url 下载到 partPath（支持 Range 续传）。
// 返回本次写入后的文件总大小。由 main 注入 jshost.FetchImageResumable。
type ResumeFetchFunc func(ctx context.Context, url string, headers map[string]string, partPath string) (written int64, err error)

type jobControl struct {
	cancel context.CancelFunc
	reason string
}

// SetSettingsStore 注入共享的运行时设置。
func (d *Downloader) SetSettingsStore(s *SettingsStore) {
	if s != nil {
		d.settings = s
	}
}

// Settings 返回当前生效的运行时设置。
func (d *Downloader) Settings() Settings {
	if d.settings == nil {
		return DefaultSettings()
	}
	return d.settings.Get()
}

// SetResumableFetch 注入可续传下载实现。
func (d *Downloader) SetResumableFetch(f ResumeFetchFunc) { d.resumeFetch = f }

// Interrupt 打断运行中的任务。reason: "pause" | "cancel"。
// 会取消当前网络请求；下载器落盘检查点后把任务置为 paused/cancelled。
func (d *Downloader) Interrupt(jobID int64, reason string) bool {
	d.ctrlMu.Lock()
	c, ok := d.controls[jobID]
	if ok {
		if c.reason == "" {
			c.reason = reason
		}
		c.cancel()
	}
	d.ctrlMu.Unlock()
	return ok
}

func (d *Downloader) beginControl(parent context.Context, jobID int64) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	c := &jobControl{cancel: cancel}
	d.ctrlMu.Lock()
	d.controls[jobID] = c
	d.ctrlMu.Unlock()
	return ctx, func() {
		d.ctrlMu.Lock()
		if cur, ok := d.controls[jobID]; ok && cur == c {
			delete(d.controls, jobID)
		}
		d.ctrlMu.Unlock()
		cancel()
	}
}

func (d *Downloader) controlReason(jobID int64) string {
	d.ctrlMu.Lock()
	defer d.ctrlMu.Unlock()
	if c, ok := d.controls[jobID]; ok {
		return c.reason
	}
	return ""
}

// partialDir 返回某任务某章的断点目录（位于 DataDir/partials 下，不污染漫画库）。
func (d *Downloader) partialDir(jobID int64, chapterID string) string {
	h := sha1.Sum([]byte(chapterID))
	return filepath.Join(d.store.DataDir(), "partials", fmt.Sprintf("job-%d", jobID), hex.EncodeToString(h[:8]))
}

// CleanupJob 删除某任务的全部断点残片（任务完成/取消/删除后调用）。
func (d *Downloader) CleanupJob(jobID int64) {
	if jobID <= 0 {
		return
	}
	_ = os.RemoveAll(filepath.Join(d.store.DataDir(), "partials", fmt.Sprintf("job-%d", jobID)))
	_ = d.store.DeleteJobPages(jobID, "")
}

type jobRunState struct {
	mu             sync.Mutex
	bytesDone      int64
	pagesDone      int
	pagesTotal     int
	maxP           float64
	lastCheckpoint time.Time
	lastLiveAt     time.Time
}

func (s *jobRunState) snapshot() (bytesDone int64, pagesDone, pagesTotal int, maxP float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bytesDone, s.pagesDone, s.pagesTotal, s.maxP
}

// RunJob 执行下载任务（兼容旧调用方，等价于 RunJobContext(Background)）。
func (d *Downloader) RunJob(jobID int64, detail *model.ComicDetail) error {
	return d.RunJobContext(context.Background(), jobID, detail)
}

// RunJobContext 执行下载任务，支持：
//   - 页级断点续传（job_pages + partials 目录）；
//   - 暂停/取消即时打断（context 取消）；
//   - 整本完成才标记 done：任何章节失败都会返回错误，由 worker 退避重试。
func (d *Downloader) RunJobContext(parent context.Context, jobID int64, detail *model.ComicDetail) error {
	if detail == nil {
		return fmt.Errorf("nil comic detail")
	}
	job, err := d.store.GetJobEx(jobID)
	if err != nil {
		return err
	}
	if job == nil {
		return fmt.Errorf("job %d not found", jobID)
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, endControl := d.beginControl(parent, jobID)
	defer endControl()
	defer func() {
		if d.hub != nil {
			d.hub.Clear(jobID)
		}
	}()

	// 决定要下载哪些章节（与旧实现一致）
	targets := detail.Chapters
	if len(targets) == 0 {
		targets = []model.Chapter{{ID: detail.ID, Title: detail.Title}}
	}
	if len(job.Chapters) > 0 {
		want := map[string]bool{}
		for _, c := range job.Chapters {
			want[c] = true
		}
		var filtered []model.Chapter
		for _, c := range targets {
			if want[c.ID] {
				filtered = append(filtered, c)
			}
		}
		if len(filtered) == 0 {
			return fmt.Errorf("none of the requested chapters exist")
		}
		targets = filtered
	}

	// 完整章节表 / 元信息落库（离线兜底详情页依赖）
	if err := d.store.SetComicChapterList(detail.Source, detail.ID, detail.Chapters); err != nil {
		d.logf("save chapter list failed for %s: %v", detail.ID, err)
	}
	if err := d.store.UpsertComic(model.Comic{
		Source: detail.Source, ID: detail.ID, Title: detail.Title, Subtitle: detail.Subtitle,
		Cover: detail.Cover, Tags: detail.Tags, Author: detail.Author, Uploader: detail.Uploader,
		Description: detail.Description,
	}, 0); err != nil {
		d.logf("save comic meta failed for %s: %v", detail.ID, err)
	}

	comicDir := comicDirName(detail.Title, detail.ID)
	baseDir := filepath.Join(d.store.LibraryDir(), comicDir)
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		return fmt.Errorf("create comic dir: %w", err)
	}
	if detail.Cover != "" {
		if err := d.saveCover(detail, baseDir); err != nil {
			d.logf("cover download failed for %s: %v", detail.ID, err)
		}
	}

	cachedSet := map[string]bool{}
	if ids, err := d.store.CachedChapterIDs(detail.Source, detail.ID); err == nil {
		cachedSet = ids
	}

	state := &jobRunState{maxP: job.Progress}
	if done, b, err := d.store.JobPageStats(jobID); err == nil {
		state.pagesDone = done
		state.bytesDone = b
	}
	if job.BytesDone > state.bytesDone {
		state.bytesDone = job.BytesDone
	}
	if job.PagesDone > state.pagesDone {
		state.pagesDone = job.PagesDone
	}

	total := len(targets)
	var failedChapters []string
	var lastErr error

	for i, ch := range targets {
		if ctx.Err() != nil {
			return d.applyStop(jobID, ctx, state)
		}
		if cachedSet[ch.ID] {
			continue
		}
		base := float64(i) / float64(total)
		step := 1.0 / float64(total)
		chapterLabel := ch.Title
		if chapterLabel == "" {
			chapterLabel = ch.ID
		}
		d.reportRunning(jobID, detail, state, base, 0, 0, 0, i+1, total, chapterLabel, "开始下载")

		err := d.downloadChapterResumable(ctx, jobID, detail, ch, baseDir, i+1, total, state, base, step)
		if err != nil {
			if ctx.Err() != nil {
				return d.applyStop(jobID, ctx, state)
			}
			d.logf("[%d/%d] chapter %s failed: %v", i+1, total, ch.ID, err)
			failedChapters = append(failedChapters, ch.ID)
			lastErr = err
			d.store.AddJobEvent(jobID, "warn", "chapter_failed",
				fmt.Sprintf("章节《%s》下载失败：%v（已完成页已保存，将自动重试）", chapterLabel, err), job.Attempts+1)
		}
	}

	// 最后一次状态检查：用户可能在最后一章完成前按了暂停/取消
	if ctx.Err() != nil {
		return d.applyStop(jobID, ctx, state)
	}
	if r := d.controlReason(jobID); r != "" {
		return d.applyStop(jobID, ctx, state)
	}

	bytesDone, pagesDone, pagesTotal, _ := state.snapshot()
	if len(failedChapters) > 0 {
		return fmt.Errorf("%d/%d chapters failed (first error: %v)", len(failedChapters), total, lastErr)
	}

	_ = d.store.UpdateJobProgress(jobID, 1, "complete", bytesDone, bytesDone, pagesDone, pagesTotal, "")
	_ = d.store.UpdateJobState(jobID, model.JobDone, 1, "complete", "")
	d.store.AddJobEvent(jobID, "info", "done",
		fmt.Sprintf("下载完成：%d 章 / %d 页 / %s", total, pagesDone, fmtBytesShort(bytesDone)), job.Attempts+1)
	if d.hub != nil {
		d.hub.SetStatus(jobID, "done", "complete")
	}
	d.CleanupJob(jobID)
	return nil
}

// applyStop 根据取消原因把任务落为 paused / cancelled / pending（中断恢复）。
func (d *Downloader) applyStop(jobID int64, ctx context.Context, state *jobRunState) error {
	reason := d.controlReason(jobID)
	if reason == "" {
		// 没有控制原因：可能是数据库标志（外部写入）或进程关闭
		if j, err := d.store.GetJobEx(jobID); err == nil && j != nil {
			switch {
			case j.CancelRequested || j.Status == model.JobCancelled:
				reason = "cancel"
			case j.PauseRequested || j.Status == model.JobPaused:
				reason = "pause"
			}
		}
	}
	bytesDone, pagesDone, pagesTotal, maxP := state.snapshot()
	switch reason {
	case "cancel":
		_ = d.store.MarkJobCancelled(jobID)
		d.CleanupJob(jobID)
		if d.hub != nil {
			d.hub.SetStatus(jobID, "cancelled", "cancelled by user")
		}
		return nil
	case "pause":
		_ = d.store.UpdateJobProgress(jobID, maxP, "paused", bytesDone, 0, pagesDone, pagesTotal, "")
		_ = d.store.MarkJobPaused(jobID)
		if d.hub != nil {
			d.hub.SetStatus(jobID, "paused", "paused by user")
		}
		return nil
	}
	// 进程关闭/外部取消：保留断点，任务回到 pending，下次启动自动续传。
	_ = d.store.UpdateJobProgress(jobID, maxP, "interrupted", bytesDone, 0, pagesDone, pagesTotal, "")
	_ = d.store.UpdateJobState(jobID, model.JobPending, maxP, "interrupted; will resume", "")
	d.store.AddJobEvent(jobID, "info", "interrupted", "任务被中断，已保存断点，稍后自动续传", 0)
	return nil
}

func (d *Downloader) reportRunning(jobID int64, detail *model.ComicDetail, state *jobRunState, base, frac float64, imageDone, imageTotal, chIdx, chTotal int, chapterTitle, message string) float64 {
	p := base + frac*(1.0/float64(maxInt(chTotal, 1)))
	if p > 0.999 {
		p = 0.999
	}
	state.mu.Lock()
	if p < state.maxP {
		p = state.maxP
	} else {
		state.maxP = p
	}
	bytesDone := state.bytesDone
	pagesDone := state.pagesDone
	pagesTotal := state.pagesTotal
	now := time.Now()
	needCheckpoint := imageTotal > 0 && now.Sub(state.lastCheckpoint) >= checkpointEvery
	if needCheckpoint {
		state.lastCheckpoint = now
	}
	state.mu.Unlock()

	msg := fmt.Sprintf("第 %d/%d 章《%s》%s", chIdx, chTotal, chapterTitle, message)
	if imageTotal > 0 {
		msg += fmt.Sprintf(" · %d/%d 页", imageDone, imageTotal)
	}
	if d.hub != nil {
		d.hub.Report(Live{
			JobID: jobID, Source: detail.Source, ComicID: detail.ID, Progress: p, Bytes: bytesDone,
			ChapterIndex: chIdx, ChapterTotal: chTotal, ChapterTitle: chapterTitle,
			ImageDone: imageDone, ImageTotal: imageTotal, Status: string(model.JobRunning), Message: msg,
		})
	}
	if needCheckpoint {
		_ = d.store.UpdateJobProgress(jobID, p, msg, bytesDone, 0, pagesDone, pagesTotal, chapterTitle)
	}
	return p
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func fmtBytesShort(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

// downloadChapterResumable 下载一章的所有页，带页级检查点与字节级 Range 续传。
func (d *Downloader) downloadChapterResumable(ctx context.Context, jobID int64, detail *model.ComicDetail, ch model.Chapter, baseDir string, chIdx, chTotal int, state *jobRunState, base, step float64) error {
	urls, err := d.run.LoadEpisodes(detail.Source, detail.ID, ch.ID)
	if err != nil {
		return fmt.Errorf("load pages: %w", err)
	}
	if len(urls) == 0 {
		return fmt.Errorf("chapter %s: source returned 0 pages (chapter may be broken or delisted)", ch.ID)
	}
	chapterLabel := ch.Title
	if chapterLabel == "" {
		chapterLabel = ch.ID
	}
	partialDir := d.partialDir(jobID, ch.ID)
	if err := os.MkdirAll(partialDir, 0o755); err != nil {
		return err
	}

	totalImgs := len(urls)
	// 读取已有检查点：已完成的页直接复用，不重复请求。
	resumed := map[int]bool{}
	var prevAttempts = map[int]int{}
	if jobID > 0 {
		if pages, err := d.store.ListJobPages(jobID, ch.ID); err == nil {
			for _, pg := range pages {
				prevAttempts[pg.Index] = pg.Attempts
				if pg.State == "done" && pg.Index >= 0 && pg.Index < totalImgs {
					if st, err := os.Stat(filepath.Join(partialDir, fmt.Sprintf("%d.img", pg.Index))); err == nil && st.Size() > 0 {
						resumed[pg.Index] = true
					}
				}
			}
		}
	}
	state.mu.Lock()
	state.pagesTotal += totalImgs
	state.mu.Unlock()

	var doneCount atomic.Int64
	// 已恢复的页也计入章内进度（它们的字节数已经计入 bytesDone）。
	for range resumed {
		doneCount.Add(1)
	}
	if n := len(resumed); n > 0 {
		d.logf("job %d chapter %s: resume with %d/%d pages already done", jobID, ch.ID, n, totalImgs)
		d.store.AddJobEvent(jobID, "info", "resume",
			fmt.Sprintf("章节《%s》从断点继续：已完成 %d/%d 页", chapterLabel, n, totalImgs), 0)
		d.reportRunning(jobID, detail, state, base, float64(n)/float64(totalImgs), n, totalImgs, chIdx, chTotal, chapterLabel, "断点续传")
	}

	type result struct {
		index int
		err   error
	}
	results := make(chan result, totalImgs)
	sem := make(chan struct{}, maxInt(d.Settings().DownloadConcurrency, 1))
	var wg sync.WaitGroup
	cfgCache := sync.Map{}

	for idx, imgURL := range urls {
		if resumed[idx] {
			continue
		}
		wg.Add(1)
		go func(idx int, imgURL string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results <- result{idx, ctx.Err()}
				return
			}
			if ctx.Err() != nil {
				results <- result{idx, ctx.Err()}
				return
			}

			const attempts = 3
			var lastErr error
			var written int64
			for try := 0; try < attempts; try++ {
				n, err := d.fetchPageToFile(ctx, detail, ch, idx, imgURL, partialDir, &cfgCache)
				if err == nil {
					written = n
					lastErr = nil
					break
				}
				lastErr = err
				if ctx.Err() != nil || !isRetriableImageError(err.Error()) {
					break
				}
				if try < attempts-1 {
					wait := time.Duration(400*(try+1)) * time.Millisecond
					select {
					case <-time.After(wait):
					case <-ctx.Done():
						lastErr = ctx.Err()
						try = attempts
					}
				}
			}
			nowDone := doneCount.Add(1)
			if lastErr != nil {
				// 记录失败检查点（保留 .part/.meta，下次续传）
				if jobID > 0 && ctx.Err() == nil {
					_ = d.store.UpsertJobPage(storeJobPage(jobID, ch.ID, idx, imgURL, "failed", 0, 0, "", "", prevAttempts[idx]+1, lastErr.Error()))
				}
				results <- result{idx, lastErr}
			} else {
				if jobID > 0 {
					_ = d.store.UpsertJobPage(storeJobPage(jobID, ch.ID, idx, imgURL, "done", written, written, "", "", prevAttempts[idx]+1, ""))
				}
				state.mu.Lock()
				state.bytesDone += written
				state.pagesDone++
				state.mu.Unlock()
				results <- result{idx, nil}
			}
			d.reportRunning(jobID, detail, state, base, float64(nowDone)/float64(totalImgs), int(nowDone), totalImgs, chIdx, chTotal, chapterLabel, "")
		}(idx, imgURL)
	}
	wg.Wait()
	close(results)

	var firstErr error
	failedIdx := []int{}
	for r := range results {
		if r.err != nil {
			failedIdx = append(failedIdx, r.index)
			if firstErr == nil {
				firstErr = r.err
			}
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if len(failedIdx) > 0 {
		d.logf("chapter %s: %d/%d images failed (first: %v)", ch.ID, len(failedIdx), totalImgs, firstErr)
		return fmt.Errorf("%d/%d images failed after retry (first: %v): %v", len(failedIdx), totalImgs, firstErr, failedIdx)
	}

	// 全部页齐备：组装到临时目录，再原子改名为最终章节目录。
	dirName := chapterDirName(ch)
	finalDir := filepath.Join(baseDir, dirName)
	tmpDir := filepath.Join(baseDir, fmt.Sprintf(".%s.tmp-%d", dirName, time.Now().UnixNano()))
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return err
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.RemoveAll(tmpDir)
		}
	}()
	var totalBytes int64
	for i := 0; i < totalImgs; i++ {
		src := filepath.Join(partialDir, fmt.Sprintf("%d.img", i))
		ext, err := sniffImageExt(src)
		if err != nil {
			return fmt.Errorf("page %d missing in partials: %w", i, err)
		}
		dst := filepath.Join(tmpDir, fmt.Sprintf("%d%s", i, ext))
		n, err := copyFile(src, dst)
		if err != nil {
			return fmt.Errorf("assemble page %d: %w", i, err)
		}
		totalBytes += n
	}
	if err := os.RemoveAll(finalDir); err != nil {
		return fmt.Errorf("clear stale chapter dir: %w", err)
	}
	if err := os.Rename(tmpDir, finalDir); err != nil {
		// 某些文件系统（跨卷/Windows 占用）不支持目录改名覆盖，退回逐文件复制
		if err2 := os.MkdirAll(finalDir, 0o755); err2 != nil {
			return fmt.Errorf("rename chapter dir: %v (fallback: %v)", err, err2)
		}
		for i := 0; i < totalImgs; i++ {
			src := filepath.Join(tmpDir, fmt.Sprintf("%d.img", i))
			ext, _ := sniffImageExt(src)
			if _, err3 := copyFile(src, filepath.Join(finalDir, fmt.Sprintf("%d%s", i, ext))); err3 != nil {
				_ = os.RemoveAll(finalDir)
				return fmt.Errorf("copy page %d: %w", i, err3)
			}
		}
		_ = os.RemoveAll(tmpDir)
	}
	cleanupTmp = false

	rel, _ := filepath.Rel(d.store.LibraryDir(), finalDir)
	if err := d.store.PutCachedChapter(model.CachedChapter{
		Source: detail.Source, ComicID: detail.ID, ChapterID: ch.ID, ChapterTitle: ch.Title,
		Dir: filepath.ToSlash(rel), PageCount: totalImgs,
		Cover: relativeTo(d.store.LibraryDir(), filepath.Join(baseDir, "cover.png")),
		Bytes: totalBytes, CreatedAt: time.Now(),
	}); err != nil {
		return err
	}
	if jobID > 0 {
		_ = d.store.DeleteJobPages(jobID, ch.ID)
	}
	_ = os.RemoveAll(partialDir)
	d.store.AddJobEvent(jobID, "info", "chapter_done",
		fmt.Sprintf("章节《%s》完成：%d 页 / %s", chapterLabel, totalImgs, fmtBytesShort(totalBytes)), 0)
	return nil
}

func storeJobPage(jobID int64, chapterID string, idx int, url, state string, bytes, total int64, etag, lastMod string, attempts int, errMsg string) store.JobPage {
	return store.JobPage{
		JobID: jobID, ChapterID: chapterID, Index: idx, URL: url, State: state,
		Bytes: bytes, Total: total, ETag: etag, LastModified: lastMod,
		Attempts: attempts, Error: errMsg,
	}
}

// fetchPageToFile 下载单页到 partials 目录的 <idx>.img，支持 Range 续传。
func (d *Downloader) fetchPageToFile(ctx context.Context, detail *model.ComicDetail, ch model.Chapter, idx int, imgURL, partialDir string, cache *sync.Map) (int64, error) {
	var cfg *ImageConfig
	if v, ok := cache.Load(imgURL); ok {
		cfg, _ = v.(*ImageConfig)
	} else {
		c, err := d.run.ImageConfigFor(detail.Source, imgURL, detail.ID, ch.ID)
		if err != nil {
			// 不要吞掉 onImageLoad 的失败：ehentai 等源 loadEp 返回的是页码，
			// 真实 URL 现查；解析失败时退回空配置会把页码当 URL 去请求。
			return 0, fmt.Errorf("image config for page %q: %w", imgURL, err)
		}
		if c == nil {
			c = &ImageConfig{}
		}
		cfg = c
		cache.Store(imgURL, cfg)
	}
	url := imgURL
	var headers map[string]string
	if cfg != nil {
		if cfg.URL != "" {
			url = cfg.URL
		}
		headers = cfg.Headers
	}
	if !isHTTPImageURL(url) {
		return 0, fmt.Errorf("image fetch: page %q resolved to unusable url %q (source returned no resolvable url)", imgURL, url)
	}
	finalPath := filepath.Join(partialDir, fmt.Sprintf("%d.img", idx))
	partPath := filepath.Join(partialDir, fmt.Sprintf("%d.part", idx))

	var written int64
	if d.resumeFetch != nil {
		n, err := d.resumeFetch(ctx, url, headers, partPath)
		if err != nil {
			return 0, err
		}
		written = n
		// 源要求字节/图片变换时，先读入再变换，结果写回 finalPath
		if cfg != nil && (cfg.OnResponseJS != "" || cfg.ModifyImageJS != "") && d.transform != nil {
			data, err := os.ReadFile(partPath)
			if err != nil {
				return 0, err
			}
			out, err := d.transform("", cfg, data)
			if err != nil {
				return 0, fmt.Errorf("transform: %w", err)
			}
			if err := os.WriteFile(finalPath+".tmp", out, 0o644); err != nil {
				return 0, err
			}
			if err := os.Rename(finalPath+".tmp", finalPath); err != nil {
				return 0, err
			}
			_ = os.Remove(partPath)
			_ = os.Remove(partPath + ".meta")
			written = int64(len(out))
		} else {
			if err := os.Rename(partPath, finalPath); err != nil {
				return 0, err
			}
			_ = os.Remove(partPath + ".meta")
		}
		if written == 0 {
			return 0, fmt.Errorf("image fetch: empty body")
		}
		return written, nil
	}

	// 退回内存下载（测试或未注入可续传实现）
	data, err := d.fetchImage(url, headers)
	if err != nil {
		return 0, err
	}
	if cfg != nil && (cfg.OnResponseJS != "" || cfg.ModifyImageJS != "") && d.transform != nil {
		data, err = d.transform("", cfg, data)
		if err != nil {
			return 0, fmt.Errorf("transform: %w", err)
		}
	}
	if len(data) == 0 {
		return 0, fmt.Errorf("image fetch: empty body")
	}
	if err := os.WriteFile(finalPath+".tmp", data, 0o644); err != nil {
		return 0, err
	}
	if err := os.Rename(finalPath+".tmp", finalPath); err != nil {
		return 0, err
	}
	return int64(len(data)), nil
}

func sniffImageExt(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	buf := make([]byte, 12)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return "", err
	}
	return imageExt(buf[:n]), nil
}

func copyFile(src, dst string) (int64, error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, in)
	cerr := out.Close()
	if err != nil {
		return n, err
	}
	if cerr != nil {
		return n, cerr
	}
	return n, nil
}
