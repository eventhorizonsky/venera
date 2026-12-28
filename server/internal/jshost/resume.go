package jshost

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ResumeResult 描述一次可续传下载的最终状态。
type ResumeResult struct {
	// BytesWritten 是文件当前总大小（续传后为完整大小）。
	BytesWritten int64
	// Total 是服务端声明的总大小（未知为 0）。
	Total        int64
	ETag         string
	LastModified string
	// Resumed 表示本次请求携带了 Range 并从断点继续。
	Resumed bool
	// ContentType 是响应头里的类型（仅作记录）。
	ContentType string
}

type resumeMeta struct {
	URL          string `json:"url"`
	ETag         string `json:"etag,omitempty"`
	LastModified string `json:"lastModified,omitempty"`
	Total        int64  `json:"total,omitempty"`
	ContentType  string `json:"contentType,omitempty"`
	UpdatedAt    int64  `json:"updatedAt"`
}

const maxResumableBytes = 256 << 20

// FetchImageResumable 把图片下载到 partPath，并支持 HTTP Range 断点续传。
//
// 语义：
//   - partPath 已存在且同 URL 的 .meta 有效时，从文件末尾发起 Range 请求；
//   - 携带 If-Range（ETag/Last-Modified）防止远端资源变化导致拼接错位；
//   - 服务端忽略 Range 返回 200 时自动截断重下；
//   - 连接中断时保留 .part 与 .meta，下一次调用从断点继续；
//   - 显式 Accept-Encoding: identity，避免 Go 自动解压与 Range 偏移错位。
//
// 注意：成功返回只代表字节完整，图片格式/变换仍由调用方校验。
func FetchImageResumable(ctx context.Context, rawURL string, headers map[string]string, partPath string) (*ResumeResult, error) {
	return fetchResumable(ctx, rawURL, headers, partPath, true)
}

func fetchResumable(ctx context.Context, rawURL string, headers map[string]string, partPath string, allowRetry bool) (*ResumeResult, error) {
	if err := os.MkdirAll(filepath.Dir(partPath), 0o755); err != nil {
		return nil, err
	}
	metaPath := partPath + ".meta"
	meta := resumeMeta{URL: rawURL}
	if b, err := os.ReadFile(metaPath); err == nil {
		var m resumeMeta
		if json.Unmarshal(b, &m) == nil && m.URL == rawURL {
			meta = m
		}
	}
	offset := int64(0)
	if st, err := os.Stat(partPath); err == nil && st.Mode().IsRegular() {
		offset = st.Size()
		// 元数据丢失/URL 变化/偏移越界 → 不能盲目续传，从头开始。
		if meta.URL != rawURL || offset > maxResumableBytes || (meta.Total > 0 && offset > meta.Total) {
			offset = 0
		}
	} else {
		offset = 0
	}
	// 上次其实已经完整下载，只差重命名：直接返回。
	if offset > 0 && meta.Total > 0 && offset == meta.Total {
		return &ResumeResult{BytesWritten: offset, Total: meta.Total, ETag: meta.ETag,
			LastModified: meta.LastModified, Resumed: true, ContentType: meta.ContentType}, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		if strings.EqualFold(k, "Accept-Encoding") || strings.EqualFold(k, "Range") || strings.EqualFold(k, "If-Range") {
			continue
		}
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	// 关闭透明 gzip：Range 偏移必须对应原始字节流。
	req.Header.Set("Accept-Encoding", "identity")
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", webUA)
	}
	if req.Header.Get("Referer") == "" {
		if o := originOf(rawURL); o != "" {
			req.Header.Set("Referer", o+"/")
		}
	}
	resumed := false
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		if meta.ETag != "" {
			req.Header.Set("If-Range", meta.ETag)
		} else if meta.LastModified != "" {
			req.Header.Set("If-Range", meta.LastModified)
		}
		resumed = true
	}

	client := imageClient(proxyProvider())
	resp, err := client.Do(req)
	if err != nil {
		writeResumeMeta(metaPath, meta, offset)
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && allowRetry {
		// 远端大小变化或 ETag 不匹配：清掉残片，从头再下一次。
		_ = os.Remove(partPath)
		_ = os.Remove(metaPath)
		return fetchResumable(ctx, rawURL, headers, partPath, false)
	}

	var total int64 = -1
	appendMode := false
	switch resp.StatusCode {
	case http.StatusPartialContent:
		start, t, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || start != offset {
			return nil, fmt.Errorf("image fetch: bad content-range %q for offset %d", resp.Header.Get("Content-Range"), offset)
		}
		total = t
		appendMode = true
	case http.StatusOK:
		// 服务端忽略了 Range（或 If-Range 判定资源已变化）：重下完整文件。
		offset = 0
		total = resp.ContentLength
		appendMode = false
	default:
		writeResumeMeta(metaPath, meta, offset)
		return nil, fmt.Errorf("image fetch: status %d for %s", resp.StatusCode, truncateURL(rawURL))
	}
	if total > maxResumableBytes {
		return nil, fmt.Errorf("image fetch: file too large (%d bytes)", total)
	}
	if resp.Header.Get("ETag") != "" {
		meta.ETag = resp.Header.Get("ETag")
	}
	if resp.Header.Get("Last-Modified") != "" {
		meta.LastModified = resp.Header.Get("Last-Modified")
	}
	if resp.Header.Get("Content-Type") != "" {
		meta.ContentType = resp.Header.Get("Content-Type")
	}
	if total > 0 {
		meta.Total = total
	}
	meta.URL = rawURL
	meta.UpdatedAt = time.Now().UnixMilli()

	flags := os.O_CREATE | os.O_WRONLY
	if !appendMode {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(partPath, flags, 0o644)
	if err != nil {
		return nil, err
	}
	if appendMode {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			f.Close()
			return nil, err
		}
	}
	buf := make([]byte, 64<<10)
	limit := int64(maxResumableBytes) - offset + 1
	n, copyErr := io.CopyBuffer(f, io.LimitReader(resp.Body, limit), buf)
	closeErr := f.Close()
	finalSize := offset + n
	if copyErr == nil && closeErr != nil {
		copyErr = closeErr
	}
	if copyErr == nil && finalSize > maxResumableBytes {
		_ = os.Remove(partPath)
		return nil, fmt.Errorf("image fetch: file exceeds %d bytes", maxResumableBytes)
	}
	if copyErr == nil && total >= 0 && finalSize != total {
		copyErr = fmt.Errorf("image fetch: unexpected EOF (got %d of %d bytes)", finalSize, total)
	}
	if copyErr == nil && finalSize == 0 {
		copyErr = fmt.Errorf("image fetch: empty body")
	}
	if copyErr != nil {
		// 保留残片与元数据，下一次从 finalSize 继续。
		meta.Total = total
		writeResumeMeta(metaPath, meta, finalSize)
		return nil, copyErr
	}
	_ = os.Remove(metaPath)
	return &ResumeResult{
		BytesWritten: finalSize, Total: finalSize, ETag: meta.ETag, LastModified: meta.LastModified,
		Resumed: resumed && resp.StatusCode == http.StatusPartialContent, ContentType: meta.ContentType,
	}, nil
}

// parseContentRange 解析 "bytes start-end/total"（total 可能是 *）。
func parseContentRange(v string) (start, total int64, ok bool) {
	v = strings.TrimSpace(v)
	if !strings.HasPrefix(strings.ToLower(v), "bytes ") {
		return 0, 0, false
	}
	rest := strings.TrimSpace(v[6:])
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		return 0, 0, false
	}
	rangePart := strings.TrimSpace(rest[:slash])
	totalPart := strings.TrimSpace(rest[slash+1:])
	dash := strings.IndexByte(rangePart, '-')
	if dash < 0 {
		return 0, 0, false
	}
	s, err1 := strconv.ParseInt(rangePart[:dash], 10, 64)
	if err1 != nil {
		return 0, 0, false
	}
	t := int64(-1)
	if totalPart != "*" {
		v, err := strconv.ParseInt(totalPart, 10, 64)
		if err != nil {
			return 0, 0, false
		}
		t = v
	}
	return s, t, true
}

func writeResumeMeta(path string, meta resumeMeta, size int64) {
	meta.UpdatedAt = time.Now().UnixMilli()
	if meta.Total > 0 && size > meta.Total {
		meta.Total = 0
	}
	b, err := json.Marshal(meta)
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, path)
	}
}
