package jshost

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func resumeTestServer(t *testing.T, payload []byte) (*httptest.Server, *[]string, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	reqs := []string{}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs = append(reqs, r.URL.Path+"|"+r.Header.Get("Range")+"|"+r.Header.Get("If-Range"))
		mu.Unlock()
		if r.URL.Path == "/missing" {
			http.NotFound(w, r)
			return
		}
		etag := `"v1"`
		if r.URL.Path == "/changed" {
			etag = `"v2"`
		}
		if r.URL.Path == "/ignore-range" {
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			_, _ = w.Write(payload)
			return
		}
		if r.Header.Get("If-Range") != "" && r.Header.Get("If-Range") != etag {
			w.Header().Set("ETag", etag)
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			_, _ = w.Write(payload)
			return
		}
		rangeH := r.Header.Get("Range")
		if strings.HasPrefix(rangeH, "bytes=") {
			start, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(rangeH, "bytes="), "-"))
			if err != nil || start >= len(payload) {
				w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
				return
			}
			w.Header().Set("ETag", etag)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(payload)-1, len(payload)))
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)-start))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[start:])
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		if r.URL.Path == "/truncate" {
			half := len(payload) / 2
			_, _ = w.Write(payload[:half])
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
				}
			}
			return
		}
		_, _ = w.Write(payload)
	})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, &reqs, &mu
}

func writePartWithMeta(t *testing.T, part string, url string, payload []byte, size int, etag string) {
	t.Helper()
	if err := os.WriteFile(part, payload[:size], 0o644); err != nil {
		t.Fatal(err)
	}
	meta := resumeMeta{URL: url, ETag: etag, Total: int64(len(payload)), UpdatedAt: 1}
	b, _ := json.Marshal(meta)
	if err := os.WriteFile(part+".meta", b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// 第一次响应中途断开：残片与元数据保留；第二次带 Range + If-Range 只取剩余字节。
func TestFetchImageResumableContinuesAfterTruncatedResponse(t *testing.T) {
	payload := make([]byte, 256*1024)
	for i := range payload {
		payload[i] = byte(i % 251)
	}
	srv, reqs, mu := resumeTestServer(t, payload)
	part := filepath.Join(t.TempDir(), "0.part")
	url := srv.URL + "/truncate"

	if _, err := FetchImageResumable(context.Background(), url, nil, part); err == nil {
		t.Fatal("first (truncated) response should return an error")
	}
	st, err := os.Stat(part)
	if err != nil || st.Size() == 0 || st.Size() >= int64(len(payload)) {
		t.Fatalf("partial file should keep the received prefix, size=%v err=%v", st, err)
	}
	got, err := os.ReadFile(part)
	if err != nil || string(got) != string(payload[:len(got)]) {
		t.Fatal("partial bytes corrupted")
	}

	res, err := FetchImageResumable(context.Background(), url, nil, part)
	if err != nil {
		t.Fatalf("second call: %v", err)
	}
	if !res.Resumed {
		t.Fatal("second call should be marked as resumed")
	}
	if res.BytesWritten != int64(len(payload)) {
		t.Fatalf("final size = %d, want %d", res.BytesWritten, len(payload))
	}
	final, _ := os.ReadFile(part)
	if string(final) != string(payload) {
		t.Fatal("resumed file content mismatch")
	}
	mu.Lock()
	defer mu.Unlock()
	last := (*reqs)[len(*reqs)-1]
	if !strings.Contains(last, "|bytes=") || !strings.Contains(last, `|"v1"`) {
		t.Fatalf("second request should carry Range and If-Range, got %q", last)
	}
}

// 服务端忽略 Range 返回 200 时必须截断重下，不能把整包追加到残片后面。
func TestFetchImageResumableServerIgnoresRange(t *testing.T) {
	payload := []byte(strings.Repeat("0123456789abcdef", 4096))
	srv, _, _ := resumeTestServer(t, payload)
	part := filepath.Join(t.TempDir(), "0.part")
	url := srv.URL + "/ignore-range"
	writePartWithMeta(t, part, url, payload, len(payload)/3, `"v1"`)
	res, err := FetchImageResumable(context.Background(), url, nil, part)
	if err != nil {
		t.Fatal(err)
	}
	if res.Resumed {
		t.Fatal("200 response must not be reported as resumed")
	}
	got, _ := os.ReadFile(part)
	if string(got) != string(payload) {
		t.Fatalf("file should be truncated and rewritten, got %d bytes", len(got))
	}
}

// ETag 变化时 If-Range 让服务端返回 200，客户端同样重下完整文件，避免拼接错位。
func TestFetchImageResumableIfRangeMismatchRestarts(t *testing.T) {
	payload := []byte(strings.Repeat("NEW-CONTENT-", 8192))
	srv, _, _ := resumeTestServer(t, payload)
	part := filepath.Join(t.TempDir(), "0.part")
	url := srv.URL + "/changed"
	writePartWithMeta(t, part, url, payload, len(payload)/2, `"v1"`)
	res, err := FetchImageResumable(context.Background(), url, nil, part)
	if err != nil {
		t.Fatal(err)
	}
	if res.Resumed {
		t.Fatal("changed ETag should force a full restart")
	}
	got, _ := os.ReadFile(part)
	if string(got) != string(payload) {
		t.Fatal("content mismatch after ETag change")
	}
}

// 残片已完整且元数据一致：不再发起网络请求。
func TestFetchImageResumableCompletePartSkipsNetwork(t *testing.T) {
	payload := []byte("complete-image-bytes")
	srv, reqs, mu := resumeTestServer(t, payload)
	part := filepath.Join(t.TempDir(), "0.part")
	url := srv.URL + "/norequest"
	writePartWithMeta(t, part, url, payload, len(payload), `"v1"`)
	res, err := FetchImageResumable(context.Background(), url, nil, part)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Resumed || res.BytesWritten != int64(len(payload)) {
		t.Fatalf("unexpected result: %+v", res)
	}
	mu.Lock()
	n := len(*reqs)
	mu.Unlock()
	if n != 0 {
		t.Fatalf("no HTTP request expected, got %d", n)
	}
}

func TestFetchImageResumableHTTPError(t *testing.T) {
	payload := []byte("x")
	srv, _, _ := resumeTestServer(t, payload)
	part := filepath.Join(t.TempDir(), "0.part")
	_, err := FetchImageResumable(context.Background(), srv.URL+"/missing", nil, part)
	if err == nil || !strings.Contains(err.Error(), "status 404") {
		t.Fatalf("want status 404 error, got %v", err)
	}
}
