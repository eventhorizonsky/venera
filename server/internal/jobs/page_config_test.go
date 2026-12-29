package jobs

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/eventhorizonsky/venera/server/internal/model"
)

// 回归 #639：错误信息里附带失败页索引列表（[109 135 ... 401 ... 403 ...]），
// 旧实现用裸子串匹配 "401"/"403"，把临时性的页解析失败误判成 HTTP 401/403，
// 导致任务被直接判死、284 页断点白费。
func TestPageListErrorNotMisclassifiedAsPermanent(t *testing.T) {
	msg := `1/1 chapters failed (first error: 125/409 images failed after retry ` +
		`(first: image config for page "109": Get "https://api.example/x": EOF): ` +
		`[109 135 147 301 401 403 404 500 503]`
	if !isRetriableError(msg) {
		t.Fatalf("page-index list containing 401/403 must not be treated as HTTP 401/403")
	}
	if !isRetriableForJob(msg) {
		t.Fatalf("isRetriableForJob should agree")
	}
	if !isRetriableImageError(msg) {
		t.Fatalf("image-level classifier must not see 401/403 in the page list")
	}
}

// 状态码必须带 HTTP 上下文：真正的 4xx 确定性失败不重试，临时性 429/5xx 重试。
func TestStatusCodesRequireHTTPContext(t *testing.T) {
	cases := []struct {
		msg  string
		want bool
	}{
		{`load comic info: Invalid Status Code 404`, false},
		{`load pages: Invalid status code: 404`, false},
		{`Invalid status code: 401`, false},
		{`Invalid Status Code 403`, false},
		{`image fetch: status 404 for https://img.example/1.jpg`, false},
		{`image fetch: status 410 for https://img.example/1.jpg`, false},
		{`Invalid status code: 302`, false},
		{`HTTP 403 Forbidden`, false},
		{`404 Not Found`, false},
		{`status: 429 for https://api.example`, true},
		{`Invalid status code: 429`, true},
		{`image fetch: status 503 for https://img.example/1.jpg`, true},
		{`invalid character '<' looking for beginning of value`, true},
		{`image config for page "7": Get "https://api.example": EOF`, true},
		{`HTTP/1.1 502 Bad Gateway`, true},
		{`ehentai 509 bandwidth limit`, true},
	}
	for _, c := range cases {
		if got := isRetriableError(c.msg); got != c.want {
			t.Errorf("isRetriableError(%q) = %v, want %v", c.msg, got, c.want)
		}
	}
	// 图片级分类与任务级使用同一套状态码判断
	if isRetriableImageError(`image fetch: status 404 for https://x/1.jpg`) {
		t.Error("image-level 404 should not be retried")
	}
	if !isRetriableImageError(`image fetch: status 509 for https://x/1.jpg`) {
		t.Error("image-level 509 should be retriable")
	}
}

// cfgFailRunner 模拟 ehentai：loadEp 返回页码，onImageLoad 现查真实 URL。
type cfgFailRunner struct {
	cfg    *ImageConfig
	cfgErr error
	pages  []string
	loads  int32
}

func (f *cfgFailRunner) LoadDetail(string, string) (*model.ComicDetail, error) { return nil, nil }
func (f *cfgFailRunner) LoadEpisodes(string, string, string) ([]string, error) {
	return f.pages, nil
}
func (f *cfgFailRunner) ImageConfigFor(string, string, string, string) (*ImageConfig, error) {
	atomic.AddInt32(&f.loads, 1)
	return f.cfg, f.cfgErr
}

// onImageLoad 失败时不能吞错退回空配置，否则会把页码 "2" 当 URL 去 fetch。
func TestImageConfigErrorIsNotSwallowed(t *testing.T) {
	st := newTestStore(t)
	run := &cfgFailRunner{
		cfgErr: fmt.Errorf(`Get "https://api.example/x": EOF`),
		pages:  []string{"0", "1", "2"},
	}
	dl := NewDownloader(st, run, 1)
	var fetchCalls int32
	dl.SetFetch(func(url string, _ map[string]string) ([]byte, error) {
		atomic.AddInt32(&fetchCalls, 1)
		return pngBytes(), nil
	})
	detail := &model.ComicDetail{
		Comic:    model.Comic{Source: "ehentai", ID: "c", Title: "t"},
		Chapters: []model.Chapter{{ID: "1", Title: "ch"}},
	}
	err := dl.downloadChapter(detail, detail.Chapters[0], st.LibraryDir())
	if err == nil {
		t.Fatal("chapter must fail when onImageLoad cannot resolve the page URL")
	}
	if !strings.Contains(err.Error(), "image config") {
		t.Fatalf("error should surface the config failure, got: %v", err)
	}
	if got := atomic.LoadInt32(&fetchCalls); got != 0 {
		t.Fatalf("fetch must not be called with unresolved page numbers, got %d calls", got)
	}
	if !isRetriableError(err.Error()) {
		t.Fatalf("config/network failure must be retriable, got %v", err)
	}
}

// 即使源返回了 nil/空配置，页码也不能被当成 URL 请求。
func TestPageNumberNeverFetchedAsURL(t *testing.T) {
	st := newTestStore(t)
	run := &cfgFailRunner{cfg: &ImageConfig{}, pages: []string{"0", "7"}}
	dl := NewDownloader(st, run, 1)
	var fetchCalls int32
	dl.SetFetch(func(url string, _ map[string]string) ([]byte, error) {
		atomic.AddInt32(&fetchCalls, 1)
		return pngBytes(), nil
	})
	detail := &model.ComicDetail{
		Comic:    model.Comic{Source: "ehentai", ID: "c2", Title: "t"},
		Chapters: []model.Chapter{{ID: "1", Title: "ch"}},
	}
	err := dl.downloadChapter(detail, detail.Chapters[0], st.LibraryDir())
	if err == nil {
		t.Fatal("chapter must fail when the resolved url is not http(s)")
	}
	if !strings.Contains(err.Error(), "invalid") && !strings.Contains(err.Error(), "unusable") {
		t.Fatalf("error should mention the unusable URL, got: %v", err)
	}
	if got := atomic.LoadInt32(&fetchCalls); got != 0 {
		t.Fatalf("fetch must not be called with a bare page number, got %d calls", got)
	}
}

// 成功路径不受影响：配置正常解析后仍按 http(s) URL 下载。
func TestNormalImageConfigFlowStillWorks(t *testing.T) {
	st := newTestStore(t)
	run := &cfgFailRunner{cfg: &ImageConfig{URL: "https://img.example/real.jpg"}, pages: []string{"0"}}
	dl := NewDownloader(st, run, 1)
	var fetchedURL string
	dl.SetFetch(func(url string, _ map[string]string) ([]byte, error) {
		fetchedURL = url
		return pngBytes(), nil
	})
	detail := &model.ComicDetail{
		Comic:    model.Comic{Source: "ehentai", ID: "c3", Title: "t"},
		Chapters: []model.Chapter{{ID: "1", Title: "ch"}},
	}
	if err := dl.downloadChapter(detail, detail.Chapters[0], st.LibraryDir()); err != nil {
		t.Fatalf("normal flow failed: %v", err)
	}
	if fetchedURL != "https://img.example/real.jpg" {
		t.Fatalf("expected resolved URL to be fetched, got %q", fetchedURL)
	}
}
