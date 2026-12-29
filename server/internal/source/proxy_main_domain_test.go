package source

import (
	"fmt"
	"testing"

	"github.com/eventhorizonsky/venera/server/internal/jshost"
)

// proxyMainTestJS 模拟 wnacg 的结构：域名数组 + domainSelection（1 起）+ 自定义域名。
const proxyMainTestJS = `
class _ProxyMain extends ComicSource {
    key = "_proxymain"
    name = "proxymain"
    version = "1.0.0"

    static domains = []

    async refreshDomains(showDialog) {
        _ProxyMain.domains = ["mirror-a.example", "mirror-b.example"]
    }

    overwriteDomains(list) { if (list && list.length) _ProxyMain.domains = list }

    comic = {
        loadInfo: async (id) => {
            let sel = this.loadSetting("domainSelection")
            sel = parseInt(sel)
            if (sel > 0 && sel - 1 >= _ProxyMain.domains.length) {
                throw "Selected domain is unavailable"
            }
            const idx = sel === 0 ? 0 : sel - 1
            return new ComicDetails({
                id: id, title: "url:" + _ProxyMain.domains[idx], cover: "",
                chapters: new Map([["1", "c1"]]), tags: new Map(), description: "",
            })
        }
    }
}
`

func TestProxyConfigured(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{"", false},
		{"none", false},
		{"NONE", false},
		{"direct", false},
		{"http://192.168.123.210:7852", true},
		{"socks5://127.0.0.1:1080", true},
	}
	for _, c := range cases {
		if got := proxyConfigured(jshost.ProxyConfig{Raw: c.raw}); got != c.want {
			t.Errorf("proxyConfigured(%q) = %v, want %v", c.raw, got, c.want)
		}
	}
}

// 配置了代理且主站可达时：直接用主站域名，不再走发布页/镜像逻辑；
// 同时把同步来的 domainSelection=3 修正为 1（单元素数组）。
func TestProxyMainDomainPreference(t *testing.T) {
	proxyMainDomains["_proxymain"] = "main.example"
	defer delete(proxyMainDomains, "_proxymain")
	oldProbe := mainDomainProbe
	mainDomainProbe = func(*Manager, string) bool { return true }
	defer func() { mainDomainProbe = oldProbe }()

	store := &initTestStore{d: map[string]map[string]any{
		"_proxymain": {"settings": map[string]any{
			"domainSelection": "3",
			"domain0":         "custom.example",
		}},
	}}
	m := newInitTestManager(t, "_proxymain", proxyMainTestJS, store)
	m.opts.Proxy = jshost.ProxyConfig{Raw: "http://192.168.123.210:7852"}

	d, err := m.LoadDetail("_proxymain", "1")
	if err != nil {
		t.Fatalf("loadInfo with proxy main domain: %v", err)
	}
	if d.Title != "url:main.example" {
		t.Fatalf("expected proxy main domain to be used, got %q", d.Title)
	}
	got, _ := store.GetSourceData("_proxymain")
	settings, _ := got["settings"].(map[string]any)
	if fmt.Sprint(settings["domainSelection"]) != "1" {
		t.Fatalf("domainSelection should be clamped to 1, got %v", settings["domainSelection"])
	}
	if settings["domain0"] != "custom.example" {
		t.Fatalf("unrelated settings must be preserved, got %v", settings["domain0"])
	}
}

// 主站探测失败（或没配代理）时回退到原有发布页/镜像逻辑。
func TestProxyMainDomainFallsBackWhenUnreachable(t *testing.T) {
	proxyMainDomains["_proxymain"] = "main.example"
	defer delete(proxyMainDomains, "_proxymain")
	oldProbe := mainDomainProbe
	mainDomainProbe = func(*Manager, string) bool { return false }
	defer func() { mainDomainProbe = oldProbe }()

	store := &initTestStore{d: map[string]map[string]any{
		"_proxymain": {"settings": map[string]any{"domainSelection": "3"}},
	}}
	m := newInitTestManager(t, "_proxymain", proxyMainTestJS, store)
	m.opts.Proxy = jshost.ProxyConfig{Raw: "http://192.168.123.210:7852"}

	d, err := m.LoadDetail("_proxymain", "2")
	if err != nil {
		t.Fatalf("fallback to mirror logic failed: %v", err)
	}
	if d.Title != "url:mirror-a.example" {
		t.Fatalf("expected mirror fallback, got %q", d.Title)
	}
}

// 未配置代理时不启用主站偏好，保持原有镜像逻辑。
func TestProxyMainDomainDisabledWithoutProxy(t *testing.T) {
	proxyMainDomains["_proxymain"] = "main.example"
	defer delete(proxyMainDomains, "_proxymain")
	oldProbe := mainDomainProbe
	mainDomainProbe = func(*Manager, string) bool { return true }
	defer func() { mainDomainProbe = oldProbe }()

	store := &initTestStore{d: map[string]map[string]any{
		"_proxymain": {"settings": map[string]any{"domainSelection": "1"}},
	}}
	m := newInitTestManager(t, "_proxymain", proxyMainTestJS, store)

	d, err := m.LoadDetail("_proxymain", "3")
	if err != nil {
		t.Fatalf("loadInfo without proxy: %v", err)
	}
	if d.Title != "url:mirror-a.example" {
		t.Fatalf("without proxy the mirror list must be used, got %q", d.Title)
	}
}
