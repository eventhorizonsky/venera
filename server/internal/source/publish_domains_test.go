package source

import (
	"reflect"
	"testing"
)

// 新版发布页 fixture：线路表内嵌在 sites 数组里（顶部 JSON + 底部 JS 两种写法），
// 页面里同时混有发布页自身、Telegram 群、APK 下载站等干扰链接。
const newFormatPublishHTML = `<html><body>
<div>永久發布頁 wnacglink.com / wnacglink.net
  <a href="https://t.me/+ZZL7LlK0nc45ZjVl">Telegram</a>
  <a href="https://edge.kestrelsync.com/android/1.2.0/125/wnacg.apk">APK</a>
</div>
<script>
window.__PUBLISH_CFG__ = {
  "releasePageUrl":"https://wnacglink.com",
  "releaseBackupUrl":"https://wnacglink.net",
  "recoveryEmail":"wnacg.link@gmail.com",
  "telegramUrl":"https://t.me/+ZZL7LlK0nc45ZjVl",
  "probeTimeoutMs":6000,
  "sites":[
    {"name":"最新線路一","url":"https://www.wnfolio.shop","probePath":"/favicon.ico","note":"本週新增 · 推薦"},
    {"name":"最新線路二","url":"https://www.wnharbor.shop","probePath":"/favicon.ico","note":"本週新增 · 推薦"},
    {"name":"備用線路三","url":"https://www.wnbooks.shop","probePath":"/favicon.ico","note":"上週保留 · 備用"},
    {"name":"備用線路四","url":"https://www.wndoujin.shop","probePath":"/favicon.ico","note":"上週保留 · 備用"}
  ],
  "androidApp":{"version":"1.2.5","apkUrl":"https://edge.kestrelsync.com/android/1.2.0/125/wnacg.apk"}
};
</script>
<script>
const cfg = {
  releasePageUrl: 'https://wnacglink.com',
  telegramUrl: 'https://t.me/+ZZL7LlK0nc45ZjVl',
  probeTimeoutMs: 6000,
  sites: [
    { name: '最新線路一', url: 'https://www.cloudwn.shop', probePath: '/favicon.ico', note: '本週新增 · 推薦' },
    { name: '最新線路二', url: 'https://www.wnmanga.shop', probePath: '/favicon.ico', note: '本週新增 · 推薦' },
    { name: '備用線路三', url: 'https://www.wnacg.buzz', probePath: '/favicon.ico', note: '舊線保留 · 備用' },
    { name: '備用線路四', url: 'https://www.wnacg.site', probePath: '/favicon.ico', note: '舊線保留 · 備用' }
  ],
  androidApp: { version: '1.2.5', apkUrl: 'https://edge.kestrelsync.com/android/1.2.0/125/wnacg.apk' }
};
</script>
</body></html>`

// 真实事故：发布页把域名全抄下来后列表变成
// wnacglink.com, wnacglink.net, t.me, ..., edge.kestrelsync.com, ...
// domainSelection=3 正好命中 t.me → 所有 wnacg 下载都 404。
func TestExtractPublishDomainsNewFormat(t *testing.T) {
	got := extractPublishDomains(newFormatPublishHTML)
	want := []string{
		"www.wnfolio.shop", "www.wnharbor.shop", "www.wnbooks.shop", "www.wndoujin.shop",
		"www.cloudwn.shop", "www.wnmanga.shop", "www.wnacg.buzz", "www.wnacg.site",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("extracted domains = %v\n want %v", got, want)
	}
	// domainSelection=3 → 下标 2 必须是真正的镜像站，而不是 Telegram
	if got[2] != "www.wnbooks.shop" {
		t.Fatalf("domainSelection=3 resolves to %q, want www.wnbooks.shop", got[2])
	}
	for _, d := range got {
		if d == "t.me" || d == "wnacglink.com" || d == "wnacglink.net" || d == "edge.kestrelsync.com" {
			t.Fatalf("non-mirror host leaked into domain list: %q", d)
		}
	}
}

// 旧版发布页：<a href="https://wnacg01.link/"> 形式仍然支持。
func TestExtractPublishDomainsOldAnchorFormat(t *testing.T) {
	body := `<html><body>
<a href="https://wnacg01.link/">线路1</a>
<a href="https://wnacg02.link/">线路2</a>
<a href="https://www.wnacg.buzz/">线路3</a>
<a href="https://www.google.cn/">google</a>
<a href="https://t.me/telegram">tg</a>
<a href="https://wnacglink.com/">发布页</a>
</body></html>`
	got := extractPublishDomains(body)
	want := []string{"wnacg01.link", "wnacg02.link", "www.wnacg.buzz"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("old-format domains = %v, want %v", got, want)
	}
}

func TestExtractPublishDomainsRejectsNonMirrors(t *testing.T) {
	body := `<a href="https://t.me/+abc">tg</a><a href="https://edge.kestrelsync.com/x.apk">apk</a>` +
		`<script>const x={apkUrl:'https://edge.kestrelsync.com/a.apk'}</script>`
	if got := extractPublishDomains(body); len(got) != 0 {
		t.Fatalf("expected no mirror domains, got %v", got)
	}
}

func TestExtractPublishDomainsDedupes(t *testing.T) {
	body := `<script>const a={sites:[{url:'https://www.wnacg.site/a'},{url:'https://www.wnacg.site/b'},{url:'http://www.wnacg.site'}]}</script>`
	got := extractPublishDomains(body)
	want := []string{"www.wnacg.site"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dedupe failed: %v", got)
	}
}
