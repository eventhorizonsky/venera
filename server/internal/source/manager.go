// Package source 管理已安装的漫画源，并在独立的 JS VM 上执行它们的方法。
package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"

	"github.com/eventhorizonsky/venera/server/internal/jshost"
	"github.com/eventhorizonsky/venera/server/internal/model"
)

// ErrSourceNotFound 表示请求的源未安装。
var ErrSourceNotFound = errors.New("source not found")

// 动态域名自愈的时间参数。
//
// 发布页（wn01.link）在国内网络下常常连不上，必须走代理；代理抖动、
// NAS 刚启动时代理还没就绪都会让一次刷新失败。所以"成功"要能复用、
// "失败"要能重试，两个都不能是一锤子买卖。
const (
	// domainCacheTTL 成功后多久内直接复用，不再打发布页。
	domainCacheTTL = 6 * time.Hour
	// domainRetryCooldown 失败后多久内不再重试，避免每个任务都去撞墙。
	domainRetryCooldown = 2 * time.Minute
)

// domainHealState 是某个源"动态域名"自愈的结果。
type domainHealState struct {
	ok      bool
	at      time.Time
	domains []string
	err     string
}

// domainHealResult 是 ensureDomains 内部的一次性结果。
type domainHealResult struct {
	ok      bool
	domains []string
	err     string
}

// Options 是 Manager 的构造参数。
type Options struct {
	DataDir string
	Store   jshost.SourceDataStore
	// InitJS 是 venera 的 assets/init.js 内容。
	InitJS   string
	Logger   func(level, title, content string)
	Limiter  jshost.RateLimiter
	RPS      float64
	Timeout  time.Duration
	Platform string
	Locale   string
	// Proxy 是访问源站点的出口代理（NAS 自身 API 不受影响）
	Proxy jshost.ProxyConfig
}

// Manager 负责源的安装、索引与执行。
//
// 每次执行都会新建一个 Host（全新 JS VM）。原因：
//  1. 源之间共享全局状态会互相污染；
//  2. 单次长跑可能泄漏内存，用完即弃最稳；
//  3. 我们按任务并发，不需要 VM 复用。
//
// 代价约 3-8ms/次初始化，相对网络 IO 可忽略。
type Manager struct {
	dataDir string
	mu      sync.RWMutex
	scripts map[string]scriptEntry
	// domainTried 记录各源"动态域名"自愈的状态：是否成功、什么时候试的、
	// 数出来哪些域名。成功结果有 TTL，失败结果有冷却，都可重试。
	domainTried map[string]domainHealState

	initJS  string
	store   jshost.SourceDataStore
	limiter jshost.RateLimiter
	logf    func(level, title, content string)
	opts    Options
}

type scriptEntry struct {
	Key     string
	Name    string
	Version string
	Path    string
	JS      string
}

// NewManager 创建源管理器并扫描已安装脚本。
func NewManager(opts Options) (*Manager, error) {
	if opts.Timeout <= 0 {
		opts.Timeout = 150 * time.Second
	}
	if opts.Logger == nil {
		opts.Logger = func(level, title, content string) {}
	}
	m := &Manager{
		dataDir: opts.DataDir,
		scripts: map[string]scriptEntry{},
		initJS:  opts.InitJS,
		store:   opts.Store,
		logf:    opts.Logger,
		opts:    opts,
		limiter: opts.Limiter,
	}
	if m.limiter == nil && opts.RPS > 0 {
		m.limiter = jshost.NewHostLimiter(opts.RPS)
	}
	if err := m.Scan(); err != nil {
		return nil, err
	}
	return m, nil
}

// Scan 重新扫描 sources 目录。
func (m *Manager) Scan() error {
	dir := filepath.Join(m.dataDir, "sources")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}

	next := map[string]scriptEntry{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".js") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		b, err := os.ReadFile(path)
		if err != nil {
			m.logf("error", "source", fmt.Sprintf("read %s: %v", e.Name(), err))
			continue
		}
		js := string(b)
		key, name, version, err := parseMeta(js)
		if err != nil {
			m.logf("warning", "source", fmt.Sprintf("skip %s: %v", e.Name(), err))
			continue
		}
		next[key] = scriptEntry{Key: key, Name: name, Version: version, Path: path, JS: js}
	}

	m.mu.Lock()
	m.scripts = next
	m.mu.Unlock()

	// 把磁盘扫描结果登记到 sources 表。
	//
	// 必要性：/api/v1/sources 与快照都读这张表。若只在 Install/InstallByKey
	// 里登记，服务端重启后（内存索引从磁盘重建、数据库却还是旧的）
	// 会出现"源明明在跑、接口返回 0 个源"的不一致。
	if rec, ok := m.store.(SourceMetaStore); ok {
		for _, s := range next {
			_ = rec.PutSource(s.Key, s.Name, s.Version, filepath.Base(s.Path))
		}
	}
	return nil
}

// parseMeta 从脚本文本中提取 key/name/version。
//
// 这里刻意不执行 JS：源可能来自网络，加载即执行会带来安全风险。
// 代价是解析是启发式的，因此失败时只跳过该源，不影响其他源。
func parseMeta(js string) (key, name, version string, err error) {
	key = firstStringField(js, "key")
	name = firstStringField(js, "name")
	version = firstStringField(js, "version")
	if key == "" {
		return "", "", "", fmt.Errorf("missing key field")
	}
	if name == "" {
		name = key
	}
	if version == "" {
		version = "0.0.0"
	}
	return key, name, version, nil
}

func firstStringField(js, field string) string {
	for _, sep := range []string{"=", ":"} {
		pat := field + " " + sep
		idx := 0
		for idx < len(js) {
			i := strings.Index(js[idx:], pat)
			if i < 0 {
				break
			}
			i += idx
			prevOK := i == 0 || js[i-1] == '\n' || js[i-1] == '\t' || js[i-1] == ' ' || js[i-1] == '\r'
			if prevOK {
				rest := strings.TrimLeft(js[i+len(pat):], " \t")
				if len(rest) > 0 && (rest[0] == '"' || rest[0] == '\'' || rest[0] == '`') {
					q := rest[0]
					if end := strings.IndexByte(rest[1:], q); end >= 0 {
						v := rest[1 : end+1]
						if !strings.Contains(v, "${") {
							return v
						}
					}
				}
			}
			idx = i + len(pat)
		}
	}
	return ""
}

// Install 写入源脚本并刷新索引。
func (m *Manager) Install(fileName, js string) error {
	if !strings.HasSuffix(fileName, ".js") {
		fileName += ".js"
	}
	fileName = filepath.Base(fileName) // 防路径穿越
	key, name, version, err := parseMeta(js)
	if err != nil {
		return err
	}
	dir := filepath.Join(m.dataDir, "sources")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, fileName)
	if err := os.WriteFile(path, []byte(js), 0o644); err != nil {
		return err
	}
	m.mu.Lock()
	m.scripts[key] = scriptEntry{Key: key, Name: name, Version: version, Path: path, JS: js}
	m.mu.Unlock()
	return nil
}

// InstallByKey 以源自身声明的 key 为文件名写入脚本。
//
// 与 Install 的区别：文件名不用 key（可能含路径分隔符），
// 而是统一用 `<key>.js`，并对不安全字符做替换——
// 这个路径来自另一端设备上送的 op，必须当成不可信输入。
func (m *Manager) InstallByKey(key, js string) error {
	if key == "" {
		return fmt.Errorf("empty source key")
	}
	safe := sanitizeFileName(key)
	dir := filepath.Join(m.dataDir, "sources")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	// 先解析元信息：脚本语法/结构不对就不落盘，避免污染源目录
	parsedKey, name, version, perr := parseMeta(js)
	if perr != nil {
		return fmt.Errorf("parse source %q: %w", key, perr)
	}
	// key 比对**不区分大小写**，并以脚本自己声明的写法为准。
	//
	// 现实的源里确实存在这种情况：komiic 的脚本声明 key 为 `Komiic`，
	// 而客户端同步时用的是规范化后的小写 `komiic`。严格比对会让这个源
	// 永远装不上（日志是 "source key mismatch: declared \"Komiic\",
	// expected \"komiic\""），用户看到的现象是"别的源都同步了，就它没有"。
	//
	// 存储一律用小写 key：下游的目录名、DB 主键、按 key 查脚本都按小写，
	// 混用两种写法会分裂成两个源。
	key = strings.ToLower(key)
	if !strings.EqualFold(parsedKey, key) {
		return fmt.Errorf("source key mismatch: declared %q, expected %q", parsedKey, key)
	}

	path := filepath.Join(dir, safe+".js")
	if err := os.WriteFile(path, []byte(js), 0o644); err != nil {
		return err
	}
	m.mu.Lock()
	m.scripts[key] = scriptEntry{Key: key, Name: name, Version: version, Path: path, JS: js}
	m.mu.Unlock()

	// 同步登记到数据库：/api/v1/sources 与快照都读这张表，
	// 只更新内存索引会导致"脚本在磁盘上、接口却查不到"。
	if rec, ok := m.store.(SourceMetaStore); ok {
		_ = rec.PutSource(key, name, version, filepath.Base(path))
	}
	return nil
}

// SourceMetaStore 是源元信息的持久化能力（由 store.Store 实现）。
//
// 单独定义接口而不是直接依赖 store 包：source 包只需要这两个方法，
// 引入整个 store 会造成循环依赖风险，也让测试替身变重。
type SourceMetaStore interface {
	PutSource(key, name, version, file string) error
	DeleteSource(key string) error
}

// sanitizeFileName 把 key 转成安全的文件名。
func sanitizeFileName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|', 0:
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		out = "source"
	}
	if len([]rune(out)) > 100 {
		out = string([]rune(out)[:100])
	}
	return out
}

// InstallFromURL 下载并安装源脚本。
func (m *Manager) InstallFromURL(fileName, jsURL string, client jshost.HTTPDoer) error {
	if client == nil {
		client = jshost.DefaultClient()
	}
	req, err := http.NewRequest(http.MethodGet, jsURL, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: status %d", jsURL, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	return m.Install(fileName, string(b))
}

// Source 描述一个已安装源。
type Source struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Path    string `json:"-"`
}

// Bundle 是分发给客户端的完整源脚本。
//
// 为什么要下发脚本本身而不只是 key/name：
// 新设备（平板/模拟器）刚装好 App 时**一个源都没有**。用户手动导入 34 个
// JS 文件是不现实的，而没有源就没法渲染收藏、没法阅读。
// 既然服务端已经为了下载而持有一份源脚本，直接复用是最省事且一致的方案
// ——两端跑的是同一版本，行为不会分叉。
type Bundle struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Script  string `json:"script"`
}

// Bundles 返回所有源的完整脚本（按 key 排序，保证输出稳定）。
func (m *Manager) Bundles() []Bundle {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Bundle, 0, len(m.scripts))
	for _, s := range m.scripts {
		out = append(out, Bundle{
			Key: s.Key, Name: s.Name, Version: s.Version, Script: s.JS,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// Bundle 返回单个源的脚本。
func (m *Manager) Bundle(key string) (Bundle, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.scripts[key]
	if !ok {
		return Bundle{}, false
	}
	return Bundle{Key: s.Key, Name: s.Name, Version: s.Version, Script: s.JS}, true
}

// List 返回所有已安装源（按 key 排序以保证输出稳定）。
func (m *Manager) List() []Source {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Source, 0, len(m.scripts))
	for _, s := range m.scripts {
		out = append(out, Source{Key: s.Key, Name: s.Name, Version: s.Version, Path: s.Path})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// Has 判断源是否已安装。
func (m *Manager) Has(key string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.scripts[key]
	return ok
}

// Name 返回源显示名。
func (m *Manager) Name(key string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if e, ok := m.scripts[key]; ok {
		return e.Name
	}
	return key
}

// Delete 删除源脚本。
func (m *Manager) Delete(key string) error {
	m.mu.Lock()
	e, ok := m.scripts[key]
	if ok {
		delete(m.scripts, key)
	}
	m.mu.Unlock()
	if !ok {
		return ErrSourceNotFound
	}
	if rec, ok := m.store.(SourceMetaStore); ok {
		_ = rec.DeleteSource(key)
	}
	return os.Remove(e.Path)
}

// withHost 创建一个 Host，执行 fn，然后销毁。
// fn 在独立 goroutine 中运行，可安全调用 h.Call。
func (m *Manager) withHost(key string, fn func(h *jshost.Host) error) error {
	m.mu.RLock()
	entry, ok := m.scripts[key]
	m.mu.RUnlock()
	if !ok {
		return ErrSourceNotFound
	}

	opts := jshost.Options{
		SourceKey:  key,
		InitJS:     m.initJS,
		SourceJS:   entry.JS,
		Store:      m.store,
		Logger:     m.logf,
		Timeout:    m.opts.Timeout,
		Platform:   m.opts.Platform,
		Locale:     m.opts.Locale,
		HTTPClient: jshost.DefaultClientWithProxy(m.opts.Proxy),
		Limiter:    m.limiter,
	}

	h, err := jshost.New(opts)
	if err != nil {
		return fmt.Errorf("new host for %s: %w", key, err)
	}
	defer h.Close()

	// 一个 Host 只被一个 goroutine 使用；RunLoop 与 fn 都在这里串行执行，
	// 因为 fn 内部只会阻塞等待，不会并发访问 VM。
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		h.RunLoop()
	}()
	defer func() {
		h.Close()
		<-loopDone
	}()

	// 复刻 App 的 js_engine.init()：源实例化后先调用其 init()，
	// 成功后才算可用。见 runInit。
	if err := m.runInit(h); err != nil {
		return err
	}
	m.ensureDomains(h, key)
	return fn(h)
}

// runInit 调用源的 init() 钩子（若存在）。
//
// 这一步不是可选的装饰：jm/wnacg 这类源把域名列表放在 init() 里异步拉取，
// 没跑 init 就直接 loadInfo，baseUrl getter 取到 undefined 下标，
// 报的却是 "Cannot read property '1' of undefined"（真正的空指针在下标处）。
//
// 失败语义（与 App 一致）：
//   - init 抛错 → 该源视为加载失败，调用方直接拿到错误；
//   - 源没有 init 或 init 非函数 → 视为成功。
func (m *Manager) runInit(h *jshost.Host) error {
	v, err := h.Call(`(async () => {
		const s = __source;
		if (!s || typeof s.init !== "function") return "skip";
		await s.init();
		return "ok";
	})()`)
	if err != nil {
		return fmt.Errorf("source init: %w", err)
	}
	_ = v
	return nil
}

// ensureDomains 修复"动态域名"源的空域名问题。
//
// wnacg 的域名列表存在 JS 静态变量 Wnacg.domains，只有用户点
// 「刷新域名列表」或开着 refreshDomainsOnStart 才会填充。App 里那是
// 内存态、进程长存，填一次管很久；服务端每个操作都新建 JS 环境
// （withHost），不补一把，域名永远为空 → baseUrl 抛
// "Selected domain is unavailable"，整个源的下载全灭。
//
// 为什么必须服务端自己取，不能靠同步：
//   - App 的 overwriteDomains() 只给静态变量赋值，**不写 settings**，
//     所以手机端刷新出来的域名根本不在 source_data 里，同步不过来；
//   - domainSelection 同步过来了（比如指向"域名 3"），但被指的那个
//     数组是空的，"选中的域名不可用"就是这么来的。
//
// 刷新失败不能永久放弃：早先这里用 domainHealed 一次性置位，
// 首次启动时代理还没起来 / 发布页抖一下，这个源就再也不重试了，
// 用户点"重试"也照样失败。改成带冷却的重试，并缓存成功结果。
// proxyMainDomains 是「启用出口代理后可以直接用主站」的源。
//
// wnacg.js 这类源把线路切换（发布页 → 镜像数组 → domainSelection）做进了
// 脚本，是为直连手机端应对站点封锁/DNS 污染准备的。NAS 已经配了出口代理时
// 这些镜像逻辑大可不必：直接请求主站更稳，也不受发布页改版、镜像站下线影响。
//
// 只在确认主站可达时采用；不可达就回退到原有的发布页镜像逻辑。
var proxyMainDomains = map[string]string{
	"wnacg": "www.wnacg.com",
}

// proxyConfigured 报告是否配置了出口代理（语义与 jshost.ProxyConfig 一致）。
func proxyConfigured(pc jshost.ProxyConfig) bool {
	raw := strings.TrimSpace(pc.Raw)
	if raw == "" || strings.EqualFold(raw, "none") || strings.EqualFold(raw, "direct") {
		return false
	}
	if strings.EqualFold(raw, "env") {
		for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
			if strings.TrimSpace(os.Getenv(k)) != "" {
				return true
			}
		}
		return false
	}
	return true
}

// proxyMainDomain 返回代理模式下该源应直接使用的主站域名，没有则返回空串。
func (m *Manager) proxyMainDomain(key string) string {
	if !proxyConfigured(m.opts.Proxy) {
		return ""
	}
	return proxyMainDomains[key]
}

// mainDomainReachable 用一次轻量 GET 探测主站是否可达（走配置的代理）。
func (m *Manager) mainDomainReachable(domain string) bool {
	client := jshost.DefaultClientWithProxy(m.opts.Proxy)
	req, err := http.NewRequest(http.MethodGet, "https://"+domain+"/", nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) "+
		"AppleWebKit/537.36 (KHTML, like Gecko) Chrome/119.0.0.0 Safari/537.36")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	resp, err := client.Do(req.WithContext(ctx))
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8<<10))
	_ = resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 400
}

// applyMainDomain 把单元素主站数组注入 JS 环境，并把选择落回第 1 个。
func (m *Manager) applyMainDomain(h *jshost.Host, key, domain string) {
	domains := []string{domain}
	m.injectDomains(h, domains)
	// wnacg 的 baseUrl 按 domainSelection（1 起）取数组下标；注入单元素后
	// 不同步修正选择会抛 "Selected domain is unavailable"。
	m.clampDomainSelection(key)
	m.mu.Lock()
	if m.domainTried == nil {
		m.domainTried = map[string]domainHealState{}
	}
	m.domainTried[key] = domainHealState{ok: true, at: time.Now(), domains: domains}
	m.mu.Unlock()
	m.logf("info", "domain heal", fmt.Sprintf("%s: proxy main domain %s", key, domain))
}

// mainDomainProbe 可被测试替换，避免单测发真实网络请求。
var mainDomainProbe = func(m *Manager, domain string) bool { return m.mainDomainReachable(domain) }

func (m *Manager) ensureDomains(h *jshost.Host, key string) {
	m.mu.RLock()
	last := m.domainTried[key]
	m.mu.RUnlock()
	// 成功过就不必再试；失败过则冷却一段时间再重新尝试。
	if last.ok && time.Since(last.at) < domainCacheTTL {
		m.applyCachedDomains(h, key)
		return
	}
	if !last.ok && time.Since(last.at) < domainRetryCooldown {
		// 冷却期内直接复用上次数出来的域名（可能为空），不重复打发布页
		m.applyCachedDomains(h, key)
		return
	}

	// 有代理时先用主站，绕过脚本里的镜像/发布页选择逻辑；主站不可达才回退。
	if dom := m.proxyMainDomain(key); dom != "" && mainDomainProbe(m, dom) {
		m.applyMainDomain(h, key, dom)
		return
	}

	v, err := h.Call(`(async () => {
		const s = __source;
		// 拿静态字段必须走 s.constructor，不能写死类名：
		// 源脚本的类名各不相同（Wnacg / Jm / …），服务端无从得知；
		// 而且宿主执行的是包在函数里的脚本，类名不在全局作用域上。
		const cls = s.constructor;
		const staticDomains = () => {
			if (!cls || !cls.domains) return [];
			return Array.isArray(cls.domains) ? cls.domains.slice() : [];
		};

		if (typeof s.refreshDomains === "function") {
			try {
				await s.refreshDomains(false);
			} catch (e) {
				return JSON.stringify({status: "error", error: String(e)});
			}
			// refreshDomains 内部吞掉了网络异常，只能从静态数组反查结果
			const d = staticDomains();
			if (d.length > 0) return JSON.stringify({status: "ok", domains: d});

			// 走到这里说明发布页没给出域名。最常见的原因是入口页 301：
			// wn01.link 会跳到当前可用的 wnacg01.link，而服务端的
			// DefaultClientWithProxy 对跨域重定向一律停在 3xx
			// （那是为了 exhentai 的登录判断，不能改），于是源脚本里
			// res.status == 200 的判断不成立，域名列表永远为空。
			// 这种情况下由服务端自己跟一次重定向，把域名捡回来。
			return JSON.stringify({status: "retry", domains: []});
		}
		if (typeof s.refreshApiDomains === "function") {
			// jm：init 里按设置刷新过；只有 domainSelection 指向的
			// 域名取不到时才需要再刷（refreshApiDomains 内部有兜底）。
			return JSON.stringify({status: "skip"});
		}
		return JSON.stringify({status: "none"});
	})()`)

	out := domainHealResult{}
	retryByOurself := false
	if err == nil && v != nil {
		raw := v.String()
		var parsed struct {
			Status  string   `json:"status"`
			Error   string   `json:"error"`
			Domains []string `json:"domains"`
		}
		if json.Unmarshal([]byte(raw), &parsed) == nil {
			out.domains = parsed.Domains
			out.ok = parsed.Status == "ok" && len(parsed.Domains) > 0
			if parsed.Error != "" {
				out.err = parsed.Error
			}
			retryByOurself = parsed.Status == "retry"
		}
	} else if err != nil {
		out.err = err.Error()
	}

	// 源自己没拿到域名（入口页 301 被跨域重定向策略挡住）。
	// 由服务端直接抓一次发布页、跟随重定向、把域名灌进 JS 环境。
	//
	// 发布页地址从源脚本自身里取（见 publishEntryURL），不在这里写死：
	// 写死的话，任何"自身刷新失败"的源都会被拿 wn01.link 的域名去污染。
	if !out.ok && retryByOurself {
		if entry := publishEntryURL(h); entry != "" {
			if domains, derr := m.fetchPublishDomains(entry); derr == nil && len(domains) > 0 {
				out.domains = domains
				out.ok = true
				m.injectDomains(h, domains)
			} else if derr != nil {
				out.err = derr.Error()
			}
		}
	}

	if out.ok {
		m.logf("info", "domain heal", fmt.Sprintf("%s: %d domains", key, len(out.domains)))
	} else if out.err != "" {
		m.logf("warning", "domain heal", fmt.Sprintf("%s: %s", key, out.err))
	}

	m.mu.Lock()
	if m.domainTried == nil {
		m.domainTried = map[string]domainHealState{}
	}
	m.domainTried[key] = domainHealState{ok: out.ok, at: time.Now(), domains: out.domains}
	m.mu.Unlock()

	// 刷新成功后同样要检查 domainSelection 是否越界。
	//
	// 这条路径和 applyCachedDomains 是两回事：这里是"刚打完发布页"，
	// 那里是"复用上次的结果"。用户的选择越界时两边都要纠正，
	// 只在缓存路径上纠正的话，首次刷新永远修不好。
	if out.ok {
		m.clampIfOutOfRange(h, key, out.domains)
	}
}

// publishEntryURL 从源脚本里读出"刷新域名"用的入口页地址。
//
// wnacg.js 里写的是 `let url = "https://wn01.link/"`。服务端要自己跟
// 重定向抓这个页面，但地址不能由 Go 硬编码——否则任何自定义源只要
// 刷新失败，都会被拿 wnacg 的域名列表污染。
//
// 取法：在源脚本里找 refreshDomains 函数体中的第一个 http(s) 字面量。
// 找不到就返回空串，调用方据此跳过兜底。
func publishEntryURL(h *jshost.Host) string {
	v, err := h.Call(`(() => {
		const s = __source;
		if (typeof s.refreshDomains !== "function") return "";
		const src = String(s.refreshDomains);
		const m = src.match(/https?:\/\/[^\s"'` + "`" + `\\]+/);
		return m ? m[0] : "";
	})()`)
	if err != nil || v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return ""
	}
	raw := strings.TrimSpace(v.String())
	if !strings.HasPrefix(raw, "http") {
		return ""
	}
	return raw
}

// fetchPublishDomains 服务端直接抓发布页，跟随重定向，提取域名列表。
//
// 为什么需要这条独立路径：源的 refreshDomains() 用 fetch() 请求入口页，
// 而服务端的 DefaultClientWithProxy 对跨域重定向一律停在 3xx
// （为 exhentai 的登录判断而设，不能改）。wn01.link 现在会 301 跳到
// wnacg01.link，于是源里 res.status == 200 不成立、域名列表永远为空，
// 整个 wnacg 源在 NAS 上全灭。
//
// 这里用跟随重定向的客户端自己抓一次，把 href 里的域名抄出来。
func (m *Manager) fetchPublishDomains(entry string) ([]string, error) {
	client := jshost.DefaultClientWithProxy(m.opts.Proxy)
	// DefaultClientWithProxy 会拦住跨域重定向，这里需要跟随，
	// 所以单独放宽策略。
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return http.ErrUseLastResponse
		}
		return nil
	}

	req, err := http.NewRequest(http.MethodGet, entry, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) "+
		"AppleWebKit/537.36 (KHTML, like Gecko) Chrome/119.0.0.0 Safari/537.36")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch publish page: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("publish page status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}

	// 发布页有新旧两种格式（新版把线路表内嵌成 sites 数组，并混有发布页
	// 自身 / Telegram / APK 下载站等链接），按结构提取并过滤，见 publish.go。
	out := extractPublishDomains(string(body))
	if len(out) == 0 {
		return nil, fmt.Errorf("no domain found on publish page")
	}
	return out, nil
}

// injectDomains 把服务端抓到的域名灌进当前 JS 环境。
func (m *Manager) injectDomains(h *jshost.Host, domains []string) {
	payload, err := json.Marshal(domains)
	if err != nil {
		return
	}
	_, _ = h.Call(`(async () => {
		const s = __source;
		const list = ` + string(payload) + `;
		if (typeof s.overwriteDomains === "function") {
			s.overwriteDomains(list);
		} else if (s.constructor) {
			s.constructor.domains = list;
		}
		return "ok";
	})()`)
}

// clampIfOutOfRange 检查 domainSelection 是否超出域名数量，越界则改回第 1 个。
func (m *Manager) clampIfOutOfRange(h *jshost.Host, key string, domains []string) {
	if len(domains) == 0 {
		return
	}
	v, err := h.Call(`(async () => {
		const s = __source;
		let sel = s.loadSetting("domainSelection");
		if (sel === undefined || sel === null) sel = 0;
		sel = parseInt(sel);
		if (isNaN(sel)) sel = 0;
		return JSON.stringify({sel: sel});
	})()`)
	if err != nil || v == nil {
		return
	}
	var parsed struct {
		Sel int `json:"sel"`
	}
	if json.Unmarshal([]byte(v.String()), &parsed) != nil {
		return
	}
	// sel == 0 表示"用自定义域名"，与数组长度无关，不算越界
	if parsed.Sel > 0 && parsed.Sel-1 >= len(domains) {
		m.clampDomainSelection(key)
	}
}

// applyCachedDomains 把上次刷新成功的域名灌回这次新建的 JS 环境。
//
// refreshDomains 拿到的是域名列表，真正生效还得走 overwriteDomains
// （就是源自己那个 "Apply" 按钮干的事）。不灌的话，冷却期内的每次
// 调用依然面对空数组、依然报 "Selected domain is unavailable"。
func (m *Manager) applyCachedDomains(h *jshost.Host, key string) {
	m.mu.RLock()
	state := m.domainTried[key]
	m.mu.RUnlock()
	if len(state.domains) == 0 {
		return
	}
	payload, err := json.Marshal(state.domains)
	if err != nil {
		return
	}
	_, _ = h.Call(`(async () => {
		const s = __source;
		const cls = s.constructor;
		const list = ` + string(payload) + `;
		if (typeof s.overwriteDomains === "function") {
			s.overwriteDomains(list);
		} else if (cls) {
			cls.domains = list;
		}
		return "ok";
	})()`)
	m.clampIfOutOfRange(h, key, state.domains)
}

// clampDomainSelection 把 domainSelection 修正为合法下标（第 1 个域名）。
//
// 只在 applyCachedDomains 判定越界时调用。读-改-写只动 domainSelection
// 这一个键，不碰同级的 domain0 / refreshDomainsOnStart。
func (m *Manager) clampDomainSelection(key string) {
	if m.opts.Store == nil {
		return
	}
	data, err := m.opts.Store.GetSourceData(key)
	if err != nil {
		return
	}
	settings, _ := data["settings"].(map[string]any)
	if settings == nil {
		settings = map[string]any{}
	}
	if fmt.Sprint(settings["domainSelection"]) == "1" {
		return
	}
	settings["domainSelection"] = "1"
	if err := m.opts.Store.MergeSourceData(key, map[string]any{"settings": settings}); err != nil {
		m.logf("warning", "clamp domain", fmt.Sprintf("%s: %v", key, err))
		return
	}
	m.logf("info", "clamp domain", key+": domainSelection -> 1（原选择超出域名数量）")
}

// ---------- 源方法封装 ----------

// LoadDetail 调用 comic.loadInfo(id)。
func (m *Manager) LoadDetail(key, comicID string) (*model.ComicDetail, error) {
	var out *model.ComicDetail
	err := m.withHost(key, func(h *jshost.Host) error {
		// 关键：在 JS 内就把章节转成有序数组。
		//
		// 两个必须处理的陷阱：
		//  1. 有些源（如 manga_dex）的 chapters 是 **JS Map** 而非普通对象，
		//     JSON.stringify(Map) 会得到 "{}"。必须判断并转成 entries。
		//  2. Go 的 map 遍历无序，因此顺序必须在 JS 侧固定下来。
		//  3. 有些源会给 Map/对象挂附加属性（如 latestChapterMarker），
		//     必须只取真正的 entry，不能当成章节。
		expr := fmt.Sprintf(`(async () => {
			const d = await __source.comic.loadInfo(%s);
			const chs = d && d.chapters;
			const chapters = [];
			let grouped = false;
			const entriesOf = (c) => {
				if (!c) return [];
				if (c instanceof Map) return Array.from(c.entries());
				if (typeof c === "object") return Object.entries(c);
				return [];
			};
			const outer = entriesOf(chs);
			// 判断是否分组：值若是对象/Map 则为分组
			for (const [k, v] of outer) {
				if (v !== null && typeof v === "object") grouped = true;
				break;
			}
			for (const [g, v] of outer) {
				if (grouped) {
					for (const [k, t] of entriesOf(v)) {
						chapters.push({id: String(k), title: String(t), group: String(g)});
					}
				} else {
					chapters.push({id: String(g), title: String(v), group: ""});
				}
			}
			return JSON.stringify({
				title: d.title || "", subtitle: d.subtitle || d.subTitle || "",
				cover: d.cover || "", description: d.description || "",
				// 作者 / 上传者：App 的 ComicDetails 用 author / uploader
				// （部分源写作 uploader，多数把作者塞在 tags 里，
				// 这里两个字段都尝试，拿不到就留空）。
				author: d.author || "", uploader: d.uploader || "",
				tags: d.tags || {}, maxPage: d.maxPage === undefined ? null : d.maxPage,
				chapters
			});
		})()`, jsString(comicID))

		v, err := h.Call(expr)
		if err != nil {
			return err
		}
		var payload struct {
			Title       string `json:"title"`
			Subtitle    string `json:"subtitle"`
			Cover       string `json:"cover"`
			Description string `json:"description"`
			Author      string `json:"author"`
			Uploader    string `json:"uploader"`
			// tags 在不同源里既可能是 map[string][]string，也可能是
			// map[string]string 或扁平数组，这里用 RawMessage 兼容。
			Tags     json.RawMessage `json:"tags"`
			MaxPage  *int            `json:"maxPage"`
			Chapters []struct {
				ID    string `json:"id"`
				Title string `json:"title"`
				Group string `json:"group"`
			} `json:"chapters"`
		}
		if err := json.Unmarshal([]byte(v.String()), &payload); err != nil {
			return fmt.Errorf("decode loadInfo: %w", err)
		}

		d := &model.ComicDetail{
			Comic: model.Comic{
				Source: key, ID: comicID, Title: payload.Title,
				Subtitle: payload.Subtitle, Cover: payload.Cover, MaxPage: payload.MaxPage,
				Author: payload.Author, Uploader: payload.Uploader,
				Description: payload.Description,
			},
			Description: payload.Description,
		}
		d.Comic.Tags = flattenTags(payload.Tags)
		for _, c := range payload.Chapters {
			d.Chapters = append(d.Chapters, model.Chapter{ID: c.ID, Title: c.Title, Group: c.Group})
		}
		d.Grouped = len(d.Chapters) > 0 && d.Chapters[0].Group != ""
		out = d
		return nil
	})
	return out, err
}

// flattenTags 把源的 tags 字段（形态多样）统一成 "namespace:tag" 列表。
//
// 已观察到的形态：
//   - {"Tags": ["a","b"], "Authors": ["x"]}
//   - {"Tags": "a, b"}            (逗号分隔字符串)
//   - ["a","b"]                   (扁平数组)
func flattenTags(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var out []string

	// 扁平数组
	var flat []string
	if err := json.Unmarshal(raw, &flat); err == nil {
		out = append(out, flat...)
		sort.Strings(out)
		return out
	}

	// map 形态
	var asMap map[string]json.RawMessage
	if err := json.Unmarshal(raw, &asMap); err == nil {
		keys := make([]string, 0, len(asMap))
		for k := range asMap {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, ns := range keys {
			var arr []string
			if err := json.Unmarshal(asMap[ns], &arr); err == nil {
				for _, t := range arr {
					out = append(out, ns+":"+t)
				}
				continue
			}
			var s string
			if err := json.Unmarshal(asMap[ns], &s); err == nil && s != "" {
				for _, t := range strings.Split(s, ",") {
					if t = strings.TrimSpace(t); t != "" {
						out = append(out, ns+":"+t)
					}
				}
			}
		}
	}
	return out
}

// LoadEpisodes 调用 comic.loadEp(id, ep)，返回图片 URL 列表。
func (m *Manager) LoadEpisodes(key, comicID, ep string) ([]string, error) {
	var urls []string
	err := m.withHost(key, func(h *jshost.Host) error {
		epArg := "null"
		if ep != "" {
			epArg = jsString(ep)
		}
		expr := fmt.Sprintf(`(async () => {
			const r = await __source.comic.loadEp(%s, %s);
			const images = (r && r.images) ? r.images : r;
			return JSON.stringify(Array.isArray(images) ? images : []);
		})()`, jsString(comicID), epArg)

		v, err := h.Call(expr)
		if err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(v.String()), &urls); err != nil {
			return fmt.Errorf("decode loadEp: %w", err)
		}
		return nil
	})
	return urls, err
}

// ImageConfig 是源为某张图片指定的加载方式（对应 App 的 ImageLoadingConfig）。
type ImageConfig struct {
	URL     string            `json:"url,omitempty"`
	Method  string            `json:"method,omitempty"`
	Data    any               `json:"data,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	// OnResponseJS 是字节级变换函数源码（异或/解密）。
	OnResponseJS string `json:"onResponseJS,omitempty"`
	// ModifyImageJS 是图片级变换函数源码（切片重排）。
	ModifyImageJS string `json:"modifyImageJS,omitempty"`
	// OnLoadFailedJS 是"换一个地址重试"的脚本源码。
	//
	// ehentai 等源在图片服务器限流/失效时，会通过 onLoadFailed 返回
	// 一个新的配置（换 nl 参数或换镜像）。没有它，一张图 509 之后
	// 就只能失败。字段保存的是函数源码，由下载器在失败时求值。
	OnLoadFailedJS string `json:"onLoadFailedJS,omitempty"`
}

// ImageConfigFor 取图片加载配置（对应 App 的 ImageLoadingConfig）。
//
// 这是下载链路上最易出错的一环：不同源用不同方式鉴权/解密。
//
// 与 App 的对齐点（lib/foundation/comic_source/parser.dart
// _parseImageLoadingConfigFunc）：源把配置函数挂在 **comic.onImageLoad**，
// 调用形如 comic.onImageLoad(url, comicId, ep)。jm 的切片重排
// （modifyImage）与图床请求头都从这里给出——早期实现误调
// s.getImageLoadingConfig（不存在），导致 jm 全部长图按原始
// 打乱顺序落盘，阅读时满屏错位横条。
func (m *Manager) ImageConfigFor(key, imageURL, comicID, ep string) (*ImageConfig, error) {
	var cfg *ImageConfig
	err := m.withHost(key, func(h *jshost.Host) error {
		expr := fmt.Sprintf(`(async () => {
			const s = __source;
			const out = {};
			const fn = s.comic && s.comic.onImageLoad;
			if (typeof fn === "function") {
				const c = await fn(%s, %s, %s, null);
				if (c) {
					if (c.url) out.url = String(c.url);
					if (c.method) out.method = String(c.method);
					if (c.data !== undefined && c.data !== null) out.data = c.data;
					if (c.headers) {
						const hh = {};
						for (const k of Object.keys(c.headers)) hh[k] = String(c.headers[k]);
						out.headers = hh;
					}
					if (typeof c.onResponse === "function") out.onResponseJS = c.onResponse.toString();
					if (c.modifyImage) out.modifyImageJS = String(c.modifyImage);
					if (typeof c.onLoadFailed === "function") out.onLoadFailedJS = c.onLoadFailed.toString();
				}
			}
			return JSON.stringify(out);
		})()`, jsString(imageURL), jsString(comicID), jsString(ep))

		v, err := h.Call(expr)
		if err != nil {
			return err
		}
		var payload ImageConfig
		if err := json.Unmarshal([]byte(v.String()), &payload); err != nil {
			return fmt.Errorf("decode image config: %w", err)
		}
		cfg = &payload
		return nil
	})
	return cfg, err
}

// Favorites 拉取源上的网络收藏（需已登录）。folder 为空表示默认收藏夹。
func (m *Manager) Favorites(key, folder string, maxPages int) ([]model.Comic, error) {
	var out []model.Comic
	err := m.withHost(key, func(h *jshost.Host) error {
		if maxPages <= 0 {
			maxPages = 5
		}
		folderArg := "null"
		if folder != "" {
			folderArg = jsString(folder)
		}
		expr := fmt.Sprintf(`(async () => {
			const s = __source;
			if (!s.favorites || !s.favorites.loadComics) return "[]";
			const all = [];
			let page = 1;
			while (page <= %d) {
				const r = await s.favorites.loadComics(page, %s);
				const list = (r && r.comics) ? r.comics : r;
				if (!list || !list.length) break;
				for (const c of list) {
					all.push({
						id: String(c.id), title: c.title || "",
						cover: c.cover || "",
						subtitle: c.subtitle || c.subTitle || "",
						tags: c.tags || []
					});
				}
				const mp = r && r.maxPage;
				if (mp && page >= mp) break;
				page++;
			}
			return JSON.stringify(all);
		})()`, maxPages, folderArg)

		v, err := h.Call(expr)
		if err != nil {
			return err
		}
		var raw []struct {
			ID       string   `json:"id"`
			Title    string   `json:"title"`
			Cover    string   `json:"cover"`
			Subtitle string   `json:"subtitle"`
			Tags     []string `json:"tags"`
		}
		if err := json.Unmarshal([]byte(v.String()), &raw); err != nil {
			return fmt.Errorf("decode favorites: %w", err)
		}
		for _, r := range raw {
			out = append(out, model.Comic{
				Source: key, ID: r.ID, Title: r.Title,
				Cover: r.Cover, Subtitle: r.Subtitle, Tags: r.Tags,
			})
		}
		return nil
	})
	return out, err
}

// Login 调用源的 account.login(username, password)，成功后数据由源自行 saveData。
func (m *Manager) Login(key, user, pass string) error {
	return m.withHost(key, func(h *jshost.Host) error {
		expr := fmt.Sprintf(`(async () => {
			const s = __source;
			if (!s.account || !s.account.login) return JSON.stringify({error: true, errorMessage: "source has no login"});
			try {
				const r = await s.account.login(%s, %s);
				return JSON.stringify({error: !!(r && r.error), errorMessage: (r && r.errorMessage) || ""});
			} catch (e) {
				return JSON.stringify({error: true, errorMessage: String(e)});
			}
		})()`, jsString(user), jsString(pass))

		v, err := h.Call(expr)
		if err != nil {
			return err
		}
		var res struct {
			Error        bool   `json:"error"`
			ErrorMessage string `json:"errorMessage"`
		}
		if err := json.Unmarshal([]byte(v.String()), &res); err != nil {
			return err
		}
		if res.Error {
			return fmt.Errorf("%s", res.ErrorMessage)
		}
		return nil
	})
}

// HasFeature 探测源是否具备某能力（用于 UI 展示与降级决策）。
func (m *Manager) HasFeature(key, feature string) (bool, error) {
	var has bool
	err := m.withHost(key, func(h *jshost.Host) error {
		expr := fmt.Sprintf(`(() => {
			const s = __source;
			const parts = %s.split(".");
			let cur = s;
			for (const p of parts) { if (cur === undefined || cur === null) return "false"; cur = cur[p]; }
			return (typeof cur === "function") ? "true" : "false";
		})()`, jsString(feature))
		v, err := h.Call(expr)
		if err != nil {
			return err
		}
		has = v.String() == "true"
		return nil
	})
	return has, err
}

// jsString 把 Go 字符串安全地嵌入 JS 字面量。
func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
