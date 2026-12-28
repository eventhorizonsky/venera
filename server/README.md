# venera-nas

Venera 漫画 App 的 NAS 服务端。用 Go 重写 App 的 JS 漫画源运行环境，在 NAS 上自动下载收藏夹内容，并提供跨设备增量同步、NAS 优先阅读，以及一个现代化的 Web 管理控制台。

```
App (Flutter, fork)  ⇄  venera-nas (Go 单容器)  →  漫画源站点
                              │
                              └─ /admin  现代管理控制台（登录 / 任务 / 库 / 账号 / 审计）
```

## 核心能力

| 能力 | 实现 |
|---|---|
| 账号配置 / 收藏 / 进度跨设备同步 | W2 增量协议（操作日志 + 游标 + 墓碑 + Lamport LWW），取代整包覆盖的 WebDAV |
| 自动下载收藏夹 | goja 跑源脚本 → 批量抓取 → 按 App 目录布局落盘 |
| 自动保全式下载 | 页级断点检查点 + HTTP Range 续传 + 指数退避重试（默认无限重试直到完成），无需人工介入 |
| 即时任务控制 | 运行中暂停 / 取消会立刻打断网络请求；暂停保留断点，恢复后只补缺失页 |
| 崩溃 / 重启自愈 | 启动时自动恢复中断任务；已下载页不重下；凭证到达自动唤醒推迟 / 登录失败任务 |
| 阅读优先从 NAS 读 | `GET /api/v1/chapter` 返回可直接加载的图片 URL |
| 现代化管理控制台 | `/admin` 内置 SPA：总览、下载队列、漫画库、数据源、同步设备、维护工具、账号与会话、审计日志、系统设置 |
| 持久化登录授权 | PBKDF2-HMAC-SHA256 密码哈希、SQLite 持久化会话（重启不掉登录）、HttpOnly + SameSite Cookie、CSRF 防护、角色权限、登录限流、审计日志 |
| 运行时策略热更新 | 下载并发、自动下载开关、最大重试次数、退避起点/封顶、库容量软上限，保存后立即生效并持久化 |

## 快速开始

```bash
# 1. 起服务（约 25MB 镜像）
VENERA_TOKEN=your-long-random-secret docker compose up -d

# 2. 打开管理控制台，首次访问会引导创建管理员账号
#    http://nas:8080/admin/
#    配置了 VENERA_TOKEN 时，初始化需要填写同一个引导令牌

# 3. 也可以在启动时用环境变量直接创建初始管理员
#    VENERA_ADMIN_USER=admin
#    VENERA_ADMIN_PASSWORD=AdminPass123   # 至少 8 位，含字母和数字

# 4. 验证
curl http://nas:8080/healthz
curl -H "Authorization: Bearer your-long-random-secret" http://nas:8080/api/v1/info
```

App 侧：**设置 → App → NAS Server**，填地址与 Token（`VENERA_TOKEN`），点 Continue。
连接成功后会自动做一次全量对齐，之后所有操作增量同步。

> 管理面板使用账号 + 会话 Cookie 登录；App 客户端继续使用 `Authorization: Bearer <VENERA_TOKEN>`。
> 两者并存、互不影响。未配置 `VENERA_TOKEN` 时，首次初始化仅允许从局域网/本机发起；初始化后 API 也需要登录会话或静态 Token。

### 忘记密码 / 离线重置

```bash
docker exec -e VENERA_NEW_PASSWORD='NewPass123' venera-nas \
  /usr/local/bin/venera-nas -reset-password admin
```

重置后该账号的所有登录会话立即失效。

## 管理控制台

访问 `http://nas:8080/admin/`。

- **总览**：库规模、存储、实时下载速度、队列分布、运行中任务实时进度、最近任务、最近审计、系统状态。
- **下载队列**：状态标签页与计数、搜索/来源/触发方式/排序、分页、批量选择操作、全部暂停/继续、重试全部失败、清理终态；任务详情抽屉展示完整元信息、失败原因、页级断点统计与事件时间线。
- **漫画库**：网格/列表视图、搜索、按来源筛选、排序；漫画详情抽屉可在线预览章节、删除章节、增量推送到下载队列、删除整本缓存。
- **数据源**：已安装源脚本、版本、登录态同步状态、缓存与任务统计；可探测漫画、只读查看源脚本、重新扫描脚本目录。
- **同步设备**：W2 客户端列表、最近同步时间、操作日志数，可移除设备及其增量日志。
- **维护工具**：清理空章节记录、校验章节页完整性、补抓缺失封面、补全元数据、补录未缓存收藏（先预览计划再入队）、断点缓存状态。
- **账号与会话**：管理员可新建/编辑/禁用/删除账号（admin / viewer 只读）、重置密码、查看与吊销持久化登录会话、吊销其他会话；所有登录用户可修改自己的密码。
- **审计日志**：登录/退出/初始化/改密、任务批量操作、账号与会话管理、设置修改、设备移除等记录（保留最近 5000 条）。
- **系统设置**：热更新下载策略、查看退避序列预览、运行环境与资源占用。
- 支持深色/浅色主题、移动端抽屉导航、SSE 实时进度、离线降级轮询；严格 CSP、所有动态内容转义输出。

### 认证与安全设计

| 项目 | 说明 |
|---|---|
| 密码存储 | PBKDF2-HMAC-SHA256，310,000 次迭代，16 字节随机盐；数据库不保存明文 |
| 会话 | 32 字节随机令牌，仅存 SHA-256 哈希；会话表持久化在 SQLite，服务重启后仍有效 |
| Cookie | `venera_session`，HttpOnly、SameSite=Lax、Path=/；HTTPS 或反代 `X-Forwarded-Proto: https` 时自动加 Secure |
| 有效期 | 普通 24 小时，记住登录 30 天；滑动续期（每 60 秒最多写一次库）；过期会话定时清理 |
| CSRF | Cookie 会话的所有写请求必须带 `X-CSRF-Token`（登录/初始化响应返回）；Bearer Token 客户端不需要 |
| 角色 | `admin` 全部权限；`viewer` 只读（可看总览/任务/库/数据源，不可写、不可管理账号/审计/设置） |
| 登录限流 | 同 IP+用户名 10 分钟内失败 8 次锁定 5 分钟；密码错误返回统一提示 |
| 保护措施 | 不能禁用/删除当前账号；不能删除或降级最后一个可用管理员；改密/禁用会吊销该账号其他会话 |
| 审计 | 关键操作全部落库；密码哈希、会话令牌哈希永不通过 API 返回 |

## 自动保全式下载

```
收藏同步 / 手动推送 / 补录
        │
        ▼
  SQLite 任务队列 ──► 调度器（next_retry_at <= now 才领取）
        │                 ▲
        ▼                 │ 临时故障：指数退避 + ±20% 抖动
  Worker（并发源任务）      │ 默认无限重试直到完成
        │
        ▼
 Downloader ── 章节级跳过（已缓存）
        │
        ├─ 页级检查点 job_pages：每页下载完成即落库 done
        │     中断/重试/重启后只补 pending / failed 的页
        │
        ├─ HTTP Range 续传：partials/<job>/<chapter>/<page>.part + .meta
        │     携带 Range + If-Range(ETag/Last-Modified)
        │     服务端返回 200（忽略 Range 或 ETag 变化）时自动截断重下
        │     显式 Accept-Encoding: identity，避免 gzip 与偏移错位
        │
        └─ 全部页齐备 → 组装到临时目录 → 原子改名到漫画库 → 写入 cached_chapters
```

关键行为：

- **退避策略**：默认 2s 起步、每次翻倍、封顶 30 分钟、±20% 抖动；`MaxAttempts=0` 表示临时故障无限重试。可在控制台实时调整并持久化。
- **永久错误**：配置缺失、登录失效、404/403 等不进入无意义重试。登录类失败在 App 重新同步凭证时自动重新排队；缺凭证时任务推迟（不消耗重试次数）并在凭证到达时立即唤醒。
- **整本完成才标记 done**：任何章节最终失败都会返回错误并触发任务级退避重试；不再出现"部分章节失败却显示已完成"。
- **快速页内重试**：单页在一次执行内最多快速重试 3 次（400ms / 800ms 退避），仍失败则交给任务级退避；下次只补这一页。
- **暂停/取消**：运行中暂停会立即取消当前请求并保存进度为 paused，断点文件保留；取消会打断并清理该任务断点，状态 cancelled；进程关闭/重启时任务回到 pending 自动续传。
- **库容量软上限**：达到上限时任务推迟 5 分钟后重试，不会失败或丢失。
- **断点位置**：`<data>/partials/job-<id>/<chapterHash>/`（`.part`、`.meta`、已完成页 `.img`）。任务完成、取消或删除时清理。

## 架构

```
┌──────────────────────────── NAS ────────────────────────────┐
│  HTTP 层                                                     │
│   ├─ /admin/*                    内嵌现代管理控制台（SPA）     │
│   ├─ /api/v1/auth/*              初始化/登录/登出/改密/会话    │
│   ├─ /api/v1/ping|info           探活/概要                    │
│   ├─ /api/v1/sync/{push,pull,snapshot}   W2 同步             │
│   ├─ /api/v1/chapter             章节缓存查询（阅读优先）     │
│   ├─ /api/v1/media/*             图片直出（支持 Range）        │
│   ├─ /api/v1/download|jobs       下载任务（App 兼容）          │
│   ├─ /api/v1/library             库阅览                       │
│   ├─ /api/v1/admin/*             管理 API                     │
│   └─ /webdav/                    W1 兼容（老客户端/迁移）      │
│                                                             │
│  认证        持久化账号/会话 · PBKDF2 · CSRF · 角色 · 审计     │
│  同步引擎    op-log · Lamport · LWW · 游标 · 回显抑制         │
│  任务引擎    SQLite 队列 · 调度器(next_retry_at) · worker 池   │
│  下载引擎    页级检查点 · Range 续传 · 退避重试 · 即时打断     │
│  源运行时    goja VM（每任务独立）· init.js 桥 · Cookie 隔离  │
│  存储        SQLite（元数据）+ 文件系统（图片 + partials）     │
└─────────────────────────────────────────────────────────────┘
```

## 为什么用 Go + goja 而不是复用 Flutter

App 的源运行在 `flutter_qjs`（QuickJS）上，强依赖 Flutter 引擎。
若把 App 做成 Linux 桌面容器，需要 GTK + X11 + WebKit，镜像 500MB+。

实测结论：**`assets/init.js` + venera-configs 全部 35 个源，在 goja 上 35/35 加载成功**，
`loadInfo → loadEp → 图片下载` 全链路可跑通（见 `cmd/probe` 与 `cmd/mocktest`）。

goja 缺少的 `TextDecoder` / `atob` / `Intl` / `Worker`，实测 35 个源**使用量为 0**；
`setTimeout` 由宿主通过 `sendMessage({method:'delay'})` 提供，与 App 语义一致。

## 兼容性关键点

### 1. `sourceKey.hashCode`

App 的收藏/历史表用 `sourceKey.hashCode`（Dart 私有哈希）作为 `type`，
不是字符串。服务端必须复现同一算法，否则永远匹配不上：

```go
// internal/hash — 已用 14 个真实源向量验证
h := uint32(0)
for _, c := range codeUnits(s) { h += c; h += h << 10; h ^= h >> 6 }
h += h << 3; h ^= h >> 11; h += h << 15
return int32(h & 0x3FFFFFFF)
```

因为这是对实现细节的依赖，服务端**同时**维护 `source_type_map` 表，
由客户端首次连接时上报权威值，之后只查表。

### 2. `Network.get` 与 `fetchBytes` 的 body 类型不同

- `Network.get/post/sendRequest` → body 是 **字符串**
- `Network.fetchBytes` / `fetch()` → body 是 **ArrayBuffer**

源大量使用 `JSON.parse(res.body)`，这个差异必须精确复现。

### 3. 章节可能是 JS `Map`

`loadInfo` 返回的 `chapters` 有的是普通对象，有的是 `Map`（如 manga_dex）。
`JSON.stringify(Map)` 会得到 `{}`，必须在 JS 内先判断并转成 entries。
同时 Map 上可能挂附加属性（如 `latestChapterMarker`），不能当成章节。

## 测试

```bash
cd server

# 全量单元测试（离线）
go test ./...

# 离线端到端（内置 mock 服务 + 自定义测试源，无需外网）
go run ./cmd/mocktest

# 真实源探测（需外网）
go run ./cmd/probe manga_dex <comicId> --download

# 管理控制台浏览器端到端冒烟（需本机 Chrome/Chromium 以 --remote-debugging-port 启动）
node scripts/e2e_admin.mjs http://127.0.0.1:8080 ./shots 9333
```

新增测试覆盖：

- `internal/auth`：PBKDF2 哈希/校验、随机盐、密码强度、令牌哈希。
- `internal/jshost/resume_test.go`：Range 续传、截断响应、服务端忽略 Range、ETag/If-Range 变化重下、完整残片免请求、HTTP 错误。
- `internal/jobs/resume_schedule_test.go`：退避策略与抖动、调度器遵守 `next_retry_at`、推迟与唤醒、登录失败自动复活、失败页自动重试且只补缺失页、最大重试次数、运行中暂停/取消即时打断与断点保留/清理。
- `internal/api/auth_api_test.go`：首次初始化与引导令牌、Cookie 属性、CSRF、重启后会话仍有效、注销、登录、只读角色、账号保护、批量任务 API 与审计。

`cmd/mocktest` 覆盖：JS 源执行 → Map 章节解析 → 干扰属性过滤 →
`getImageLoadingConfig` 头透传 → 并发下载 → 目录布局 → 库索引 → PNG 校验。

## 目录布局

与 App 的 `LocalManager` 完全一致，因此客户端"本地阅读"逻辑可零改动复用：

```
/library/
  <漫画标题> [<id前8位>]/
    cover.png
    <章节ID>/
      0.png
      1.jpg
      ...
```

断点缓存位于数据目录（不污染漫画库）：

```
/data/partials/job-<id>/<chapterHash>/
  0.img            # 已完成页（尚未组装入库）
  1.part           # 未完成页的字节残片
  1.part.meta      # URL / ETag / Last-Modified / 总大小
```

## 配置

全部通过环境变量，无需挂载配置文件：

| 变量 | 默认 | 说明 |
|---|---|---|
| `VENERA_LISTEN` | `:8080` | 监听地址 |
| `VENERA_DATA_DIR` | `/data` | 元数据/源脚本/断点缓存 |
| `VENERA_LIBRARY_DIR` | `/library` | 漫画文件 |
| `VENERA_TOKEN` | 空 | App 客户端 Bearer Token，同时是首次 Web 初始化的引导令牌；为空时首次初始化仅允许局域网/本机 |
| `VENERA_ADMIN_USER` / `VENERA_ADMIN_PASSWORD` | 空 | 无账号时启动自动创建初始管理员（密码需 ≥8 位且含字母数字） |
| `VENERA_SESSION_HOURS` | `24` | 普通登录会话有效期（小时，滑动续期） |
| `VENERA_REMEMBER_DAYS` | `30` | 记住登录的会话有效期（天） |
| `VENERA_PUBLIC_BASE_URL` | 空 | 反代场景的外部地址 |
| `VENERA_WORKERS` | `4` | 并发源任务数（重启生效） |
| `VENERA_DOWNLOAD_CONCURRENCY` | `6` | 单章图片并发初始值（之后可在控制台热更新） |
| `VENERA_GLOBAL_RPS` | `3` | 每站点限速 |
| `VENERA_AUTO_DOWNLOAD_FAVORITES` | `true` | 收藏后自动排队初始值（之后可在控制台热更新） |
| `VENERA_MAX_LIBRARY_BYTES` | `0` | 库容量软上限初始值（0 不限） |
| `VENERA_PROXY` / `VENERA_PROXY_BYPASS` | 直连 / 内网直连 | 源站出口代理 |
| `VENERA_WEBDAV_USER/PASS` | venera/venera | WebDAV 兼容凭据 |

运行时设置（重试次数、退避起点/封顶、下载并发、自动下载、库容量上限）保存在 SQLite `settings` 表的 `runtime_settings` 键，优先级高于环境变量初始值。

## 管理 API 速览

所有 `/api/v1/admin/*` 需要管理员会话（读接口 viewer 可用，写接口仅 admin）或静态 Bearer Token。

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/v1/auth/status` | 公开：是否已初始化、是否已登录、引导令牌要求 |
| POST | `/api/v1/auth/setup` | 首次初始化管理员（需引导令牌或内网来源） |
| POST | `/api/v1/auth/login` / `logout` | 登录 / 退出 |
| GET | `/api/v1/auth/me` | 当前主体与 CSRF Token |
| POST | `/api/v1/auth/password` | 修改自己的密码 |
| GET | `/api/v1/admin/overview` | 总览聚合（统计、队列计数、实时帧、最近任务/审计、系统信息） |
| GET | `/api/v1/admin/jobs` | 任务列表：`status/source/origin/q/sort/limit/offset`，返回 `counts` |
| GET | `/api/v1/admin/jobs/{id}` / `events` | 任务详情（含事件、页检查点） |
| POST | `/api/v1/admin/jobs/bulk` | 批量：pause/resume/cancel/retry/top/untop/delete/pause-all/resume-all/retry-failed/delete-finished |
| POST | `/api/v1/jobs/{id}/{action}` | 单任务动作（同上，含 delete） |
| GET | `/api/v1/admin/library` | 库列表：`source/q/sort/limit/offset` |
| GET | `/api/v1/admin/comic` / `chapters` | 漫画详情 / 章节 |
| POST | `/api/v1/admin/comic/delete` / `chapter/delete` | 删除缓存 |
| GET | `/api/v1/admin/sources` | 源列表 + 任务/缓存/登录态统计 |
| GET | `/api/v1/admin/clients` / DELETE `/{id}` | 同步设备 |
| GET/POST | `/api/v1/admin/users`、PATCH/DELETE `/{id}` | 账号管理 |
| GET | `/api/v1/admin/sessions`、DELETE `/{id}` | 会话管理 |
| GET | `/api/v1/admin/audit` | 审计日志 |
| GET/PUT | `/api/v1/admin/settings` | 运行时设置读写 |
| GET | `/api/v1/admin/system` | 系统信息 |
| POST | `/api/v1/admin/maintenance/{refetch-covers,audit-pages,zero-pages}` | 维护工具 |

## 迁移旧数据

已有的 `.venera` 同步包可直接导入：

```bash
docker run --rm -v $(pwd)/data:/data -v $(pwd)/library:/library \
  -v $(pwd)/old.venera:/tmp/old.venera \
  ghcr.io/eventhorizonsky/venera-nas:latest -import -archive /tmp/old.venera
```

或直接把 `.venera` 文件 PUT 到 `/webdav/`，服务端会自动解包导入。

## 升级说明（从旧版服务端）

- SQLite 自动迁移：新增 `users`、`sessions`、`audit_log`、`job_events`、`job_pages` 表，以及 `jobs` 的调度/进度列；旧数据原样保留。
- 旧版内嵌面板使用 Bearer Token 输入框；新版改用账号登录，首次访问 `/admin/` 会引导创建管理员。若设置了 `VENERA_TOKEN`，初始化时需填写同一个值作为引导令牌。
- 旧任务在服务重启后自动恢复；已有缓存章节不会重下。
- 旧 `VENERA_AUTO_DOWNLOAD_FAVORITES`、`VENERA_DOWNLOAD_CONCURRENCY` 等继续作为首次启动初始值；之后可在控制台修改并持久化。

## 已知限制

- **Cloudflare 挑战**：容器内无法过验证。缓解：复用同步包里的 `cf_clearance` Cookie；仍失败则该源降级为"仅 App 端下载"。
- **WebView 登录**：`loginWithWebview` 类源无法在服务端登录。先在 App 内登录，同步包会带上 `comic_source/*.data` 与 `cookie.db`。
- **`modifyImage` 源**：仅 `jm.js` 使用（长图切片）。已用 Go 图像库实现等价逻辑，WebP 输出不支持（输入支持 png/jpg/gif）。
- **源可用性**：站点改版会导致单源失效；采用按源隔离，单源失败不影响其他。
- **永久性错误**：配置缺失、404 等确定性错误不会无限重试；登录类失败会在凭证更新后自动复活，其余可在任务页手动重试。

## 许可证

与上游 Venera 一致。仅限个人自用。
