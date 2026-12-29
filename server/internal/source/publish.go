package source

import (
	"net/url"
	"regexp"
	"strings"
)

// 发布页域名提取。
//
// 背景：wnacg 的发布页（wnacglink.com，旧入口 wn01.link 301 过去）在
// 2026-12 改版：不再用 <a href="https://镜像域名"> 罗列线路，而是把线路表
// 内嵌成 sites 数组（页面顶部是一份 JSON，底部脚本里是一份 JS 对象字面量），
// 同时还混有发布页自身、Telegram 群、APK 下载域名等大量无关链接。
// 早先「把页面里所有 http(s) 域名按出现顺序全抄下来」的做法于是把
// wnacglink.com / t.me / edge.kestrelsync.com 当成了镜像；App 同步过来的
// domainSelection=3 正好指向第 3 个（t.me），所有 wnacg 下载于是变成
// Telegram 的 404。
//
// 现在按结构提取：优先读 sites 条目的 url 字段，其次才是旧版的
// <a href> 链接，并剔除发布页/社交/下载站等非镜像域名。

var (
	// 匹配 sites 条目里的 url 字段：同时兼容 JSON 的 "url": "https://…"
	// 和 JS 对象字面量的 url: 'https://…'。
	// 前面要求非标识符字符，避免命中 apkUrl 之类的其它字段。
	publishURLFieldRe = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9_])["']?url["']?\s*[:=]\s*["'](https?://[^"'\s]+)["']`)
	// 旧版发布页：<a href="https://wnacg01.link/">…</a>
	publishHrefRe = regexp.MustCompile(`(?i)href\s*=\s*["'](https?://[^"'\s>]+)["']`)
	// 最后兜底：页面里任何 http(s) 字面量（仅当上面两种都没结果时使用）
	publishAnyURLRe = regexp.MustCompile(`https?://([^/"'\s<>]+)`)
)

// nonMirrorHostKeywords 是发布页里出现、但绝不该当成漫画站镜像的主机关键字：
// 发布页/入口页自身、Telegram 群、APK 包下载站、邮箱、统计/CDN 域名。
var nonMirrorHostKeywords = []string{
	"wn01.link", "wnacglink",
	"t.me", "telegram",
	"kestrelsync",
	"google", "cloudflare", "cdn-cgi", "gmail", "w3.org",
}

func isMirrorHost(host string) bool {
	if host == "" || !strings.Contains(host, ".") {
		return false
	}
	low := strings.ToLower(host)
	if strings.ContainsAny(low, " /\\\"'<>") {
		return false
	}
	for _, bad := range nonMirrorHostKeywords {
		if strings.Contains(low, bad) {
			return false
		}
	}
	return true
}

func hostFromURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// extractPublishDomains 按页面出现顺序提取镜像域名并去重。
func extractPublishDomains(body string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(host string) {
		host = strings.ToLower(strings.TrimSpace(host))
		if seen[host] || !isMirrorHost(host) {
			return
		}
		seen[host] = true
		out = append(out, host)
	}

	// 1) 新版：sites 数组的 url 字段
	for _, m := range publishURLFieldRe.FindAllStringSubmatch(body, -1) {
		add(hostFromURL(m[1]))
	}
	if len(out) > 0 {
		return out
	}
	// 2) 旧版：<a href="https://…">
	for _, m := range publishHrefRe.FindAllStringSubmatch(body, -1) {
		add(hostFromURL(m[1]))
	}
	if len(out) > 0 {
		return out
	}
	// 3) 兜底：页面里任意 http(s) 域名（仍会过滤非镜像主机）
	for _, m := range publishAnyURLRe.FindAllStringSubmatch(body, -1) {
		add(m[1])
	}
	return out
}
