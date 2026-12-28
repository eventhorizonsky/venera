package api

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// 管理面板前端以静态资源内嵌进二进制：无需 Node 构建链、零外部 CDN 依赖，
// 仍保持现代 SPA 的结构（独立 HTML / CSS / JS）。
//
//go:embed adminui/*
var adminFS embed.FS

func adminAsset(name string) ([]byte, bool) {
	name = strings.TrimPrefix(path.Clean("/"+name), "/")
	if name == "" || strings.Contains(name, "..") {
		return nil, false
	}
	b, err := fs.ReadFile(adminFS, "adminui/"+name)
	if err != nil {
		return nil, false
	}
	return b, true
}

func (s *Server) handleAdminIndex(w http.ResponseWriter, r *http.Request) {
	b, ok := adminAsset("index.html")
	if !ok {
		http.Error(w, "admin ui not embedded", http.StatusInternalServerError)
		return
	}
	html := strings.ReplaceAll(string(b), "__VERSION__", s.cfg.Version)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy",
		"default-src 'self'; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'")
	_, _ = w.Write([]byte(html))
}

func (s *Server) handleAdminAsset(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	b, ok := adminAsset(name)
	if !ok {
		http.NotFound(w, r)
		return
	}
	switch {
	case strings.HasSuffix(name, ".css"):
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	case strings.HasSuffix(name, ".js"):
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	case strings.HasSuffix(name, ".svg"):
		w.Header().Set("Content-Type", "image/svg+xml")
	case strings.HasSuffix(name, ".json"):
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	default:
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(b)
}
