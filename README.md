# zBlog

[![Version](https://img.shields.io/badge/version-0.0.1-blue.svg)](#)
[![Go](https://img.shields.io/badge/Go-1.25+-00ADD8.svg)](https://go.dev/)
[![SQLite](https://img.shields.io/badge/SQLite-WAL%20%7C%20Zero%20CGO-003B57.svg)](https://www.sqlite.org/)
[![Docker](https://img.shields.io/badge/Docker-Distroless%20%7C%20Non--Root-2496ED.svg)](https://www.docker.com/)
[![License](https://img.shields.io/badge/License-MIT-green.svg)](./LICENSE)

**zBlog** 是一款基于 **Go 1.25**、**SQLite WAL（纯 Go 零 CGO）** 与 **内置自动纯静态化引擎（SSG）** 打造的轻量化博客系统。项目高还原复刻了经典 Joe 主题的清爽卡片美学与阅读体验，同时从底层进行了现代化重构，原生集成 **SEO / GEO 优化**、**内置评论与用户中心**、**多渠道异步通知**、**AI 写作辅助** 以及 **真人/搜索蜘蛛/AI 爬虫流量分析看板**，以单一非 root Docker 容器开箱即用。

> 当前版本：`v0.0.1`

---

## 核心特性

### 1. 写完即纯静态化（内置 SSG 引擎）
- **两级原子构建**：后台发布或修改内容后自动触发构建，支持单篇正文微增量（L1 Patch）与全量双缓冲相对软链原子切换（L2 Full Build），并发读零中断。
- **静态产物与预压缩**：自动生成 `.br`（Brotli）与 `.gz`（Gzip）伴生文件，输出区分编码的 `ETag` 与 `Vary: Accept-Encoding`，前台读流量几乎零数据库查询。
- **全站发现文件**：自动维护 `/sitemap.xml`、`/rss.xml`、`/atom.xml`、`/robots.txt` 与 `/search-index.json`。

### 2. SEO 与 GEO（生成式引擎优化）双轨支持
- **规范永久链接与自动 301**：文章采用 `/posts/{slug}.html` 语义化路径，分类/标签/归档/独立页采用规范目录型 URL，修改 Slug 自动记录并扁平化 301 重定向。
- **面向 AI 检索的 GEO 能力**：
  - 自动生成全站 `/llms.txt` 索引与每篇已发布文章的 `/posts/{slug}.md` 原始 Markdown 镜像；
  - 单 `@graph` JSON-LD 结构化数据（`WebSite` / `Article` / `Person` / `BreadcrumbList` / 自动识别正文的 `FAQPage`），支持配置博主职业头衔与擅长领域；
  - 文章页直出核心摘要卡片与实质内容更新时间。
- **OpenAI 兼容 AI 辅助**：支持在后台一键生成 SEO 标题、描述、核心摘要、标签及常见问题（FAQ），并内置 `refresh-seo` 命令行工具支持全站批量补齐。
- **搜索引擎集成**：支持首页按需输出 Google / Bing 站长验证 Meta，以及可选 IndexNow 异步防抖批量推送。

### 3. 高还原轻量化阅读体验
- **零外部前端框架**：纯 Go `html/template` + 原生 CSS/JS 打包进单二进制文件，全链路采用线性与彩色 SVG Sprite。
- **标志性交互与排版**：双层吸顶导航（文章页下滑平滑切换文章标题、可配置折叠阈值与彩色导航图标）、Hero 多层动态波浪、零 Swiper CSS Scroll Snap 轮播、推荐横排卡、4 种文章卡片模式与无图自动降级、二级子分类与父分类聚合。
- **阅读与主题定制**：亮/暗双色首帧防闪白切换（`html[data-theme="dark"]`）、可自定义主题主色与页面加载过渡动画、Chroma 服务端代码高亮、静态吸顶 TOC 目录、原生 `<video>` 排版以及内置泡泡/阿鲁表情包。

### 4. 内置评论、用户中心与多渠道通知
- **灵活评论方案**：默认启用内置两层楼层评论（支持先审后发、XSS 白名单消毒、表情面板、博主回复标识），也可切换为 Giscus / Twikoo / Artalk 或关闭评论。
- **前台用户体系**：支持邮箱验证码注册与登录、独立个人账号设置页、评论/点赞/站内消息记录中心；系统自动关联博主前台账号，且严格保持前后台凭据隔离。
- **多渠道异步通知**：支持配置 **Telegram Bot**、**企业微信 Webhook** 与 **SMTP 邮件** 多渠道通知（支持新评论、回复、新文章发布事件订阅及在线测试推送）。

### 5. 真人访问与搜索引擎 / AI 爬虫流量看板
- 区分统计**真人访问**、**传统搜索引擎蜘蛛**（Googlebot、Bingbot、Baiduspider、YandexBot、Applebot 等）与 **AI 爬虫**（OAI-SearchBot、ChatGPT-User、PerplexityBot、ClaudeBot、GPTBot、DeepSeekBot、Bytespider 等实时检索与训练爬虫）。
- 内存聚合 + 定时刷盘 + 优雅停机全量落盘，不触动文章实质更新时间；后台提供可视化趋势、明细查询与按保留天数自动/手动清理。

### 6. 极简管理后台与纵深安全防线
- **12 模块一体化 SPA 后台**：数据概览、流量分析、文章管理、分类标签、页面管理、媒体资源、评论管理、用户管理、顶部导航、友情链接、通知管理、站点设置。
- **Markdown 创作台与无锁死迁移**：支持实时分栏预览、受鉴权草稿预览、拖拽/粘贴上传、`cwebp` 防解压炸弹与去 EXIF 自动转码、大文件附件/视频插入（默认上限 500MB，可配至 2048MB），以及标准 Markdown（YAML Frontmatter）ZIP 一键导入/导出。
- **安全机制**：Argon2id 密码哈希、Go 1.25 `CrossOriginProtection` + 自定义头双重 CSRF 防护、Real-IP 登录限流防爆破、本地 32 字节主密钥 AES-256-GCM 加密存储 AI Key 与通知密钥（零明文回显）、默认阻止出站 SSRF 访问私网地址、支持后台在线热更新信任反代 CIDR 与真实 IP 请求头。

---

## 快速开始

### 方式一：Docker Compose（推荐）

本项目默认提供基于 `scratch` 的多阶段极简镜像（无 Shell、非 root `10001:10001`、只读根文件系统、内置健康探针）：

```bash
git clone https://github.com/kong-hen/zBlog.git
cd zBlog

cp .env.example .env
# 生产环境请修改 .env 中的 ZBLOG_SITE_URL 为正式 https:// 域名（无尾斜杠）
docker compose up -d --build
```

启动后访问：
- 前台首页：`http://127.0.0.1:8080/`
- 管理后台（首次访问自动进入管理员初始化向导）：`http://127.0.0.1:8080/admin/`
- 健康探针：`http://127.0.0.1:8080/healthz`

> 若希望通过环境变量自动创建初始管理员账号，可在首次启动前填写 `.env` 中的 `ZBLOG_ADMIN_USER` 与 `ZBLOG_ADMIN_PASSWORD`（建号完成后可随时从 `.env` 移除）。

### 方式二：源码本地编译运行

环境要求：Go `1.25+`（可选安装 `cwebp` 用于图片自动转码为 WebP；未安装时会自动降级保留原图）。

```bash
git clone https://github.com/kong-hen/zBlog.git
cd zBlog

# 编译二进制
go build -trimpath -ldflags="-s -w -X main.version=0.0.1" -o ./bin/zblog ./cmd/zblog

# 本地运行（指定数据目录与站点地址）
ZBLOG_DATA_DIR=./data \
ZBLOG_SITE_URL=http://127.0.0.1:8080 \
ZBLOG_ADDR=127.0.0.1:8080 \
./bin/zblog serve
```

---

## 环境变量配置

完整模板见 [.env.example](./.env.example)。

| 变量名 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `ZBLOG_SITE_URL` | `http://localhost:8080` | 站点唯一权威基址，生产环境务必设为正式 `https://` 域名（无尾斜杠） |
| `ZBLOG_ADDR` | `:8080` | 进程内部 HTTP 监听地址 |
| `ZBLOG_DATA_DIR` | `/data` | 运行时数据根目录（数据库、密钥、媒体上传与静态产物） |
| `ZBLOG_BIND_HOST` | `127.0.0.1` | Docker Compose 宿主机端口绑定地址（可按需设为 `0.0.0.0` 或指定网卡 IP） |
| `ZBLOG_HOST_PORT` | `8080` | Docker Compose 宿主机映射端口 |
| `ZBLOG_ADMIN_PATH` | `/admin` | 管理后台访问路径前缀（支持自定义隐蔽路径，如 `/studio-portal`） |
| `ZBLOG_ADMIN_USER` | 空 | 可选：首次启动自动创建的管理员用户名（3–32 位无空白字符） |
| `ZBLOG_ADMIN_PASSWORD` | 空 | 可选：首次启动自动创建的管理员密码（8–128 位，仅首次无管理员时生效） |
| `ZBLOG_TRUSTED_PROXIES` | `127.0.0.1/32,::1/128` | 信任反代 CIDR 白名单（逗号分隔）；可在管理后台「站点设置」中热更新覆盖 |
| `ZBLOG_REAL_IP_HEADER` | 空 | 可选：锁定真实 IP 请求头（留空由后台控制，默认 `X-Forwarded-For`；如 `CF-Connecting-IP`、`EO-Connecting-IP`） |
| `ZBLOG_INDEXNOW_KEY` | 空 | 可选：IndexNow 主动推送密钥（32–128 位字母、数字或连字符） |
| `ZBLOG_AI_BASE_URL` | 空 | 可选：OpenAI 兼容 API 基址（环境变量优先于后台站点设置） |
| `ZBLOG_AI_API_KEY` | 空 | 可选：OpenAI 兼容 API Key |
| `ZBLOG_AI_MODEL` | 空 | 可选：AI 模型名称 |
| `ZBLOG_MAX_UPLOAD_MB` | `500` | 单文件上传体积上限（MB，范围 `1–2048`） |
| `ZBLOG_WEBP_QUALITY` | `82` | `cwebp` 转码压缩质量（范围 `1–100`） |
| `ZBLOG_ALLOW_PRIVATE_OUTBOUND` | `false` | 是否允许 AI / Webhook / SMTP 访问私网地址（生产环境保持 `false` 防 SSRF） |
| `ZBLOG_HSTS` | `false` | 当 `ZBLOG_SITE_URL` 为 `https://` 时是否附加 HSTS 响应头 |
| `ZBLOG_LOG_LEVEL` | `info` | JSON 结构化日志级别：`debug` / `info` / `warn` / `error` |
| `TZ` | `Asia/Shanghai` | 容器与流量日统计时区 |

---

## 反向代理与 CDN 接入

zBlog 采用纯单容器架构，HTTPS 证书终止与负载均衡建议交由宿主机已有 Nginx、Caddy 或 CDN 承担。

> **重要提示**：宿主机反代经 Docker 网桥转发至 `127.0.0.1:8080` 时，容器看到的直连来源 IP 往往是 Docker 网关（如 `172.17.0.1` 或 Compose 自定义网段）。请将对应反代网段（如 `172.16.0.0/12`）添加到 `ZBLOG_TRUSTED_PROXIES`（或在管理后台「站点设置 → 信任反代」中配置），否则登录防爆破、30 分钟阅读去重与流量来源识别将无法获取真实客户端 IP。若前置无固定回源网段的 CDN，请务必在源站防火墙仅放行 CDN 回源后再配置对应规则。

### Nginx 示例

```nginx
client_max_body_size 512m;

location / {
    proxy_pass http://127.0.0.1:8080;
    proxy_http_version 1.1;
    proxy_request_buffering off;
    proxy_read_timeout 600s;
    proxy_send_timeout 600s;
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_set_header Accept-Encoding $http_accept_encoding;
    gzip off; # 保留 zBlog 预生成的 .br/.gz 静态压缩直出
}
```

### Caddy 示例

```caddyfile
blog.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

### Cloudflare / 边缘 CDN 提示
- `/assets/*` 与 `/uploads/*` 默认返回长期 `immutable` 缓存头，静态 HTML 页面返回 `max-age=60, must-revalidate`。
- 若接入 Cloudflare 或腾讯云 EdgeOne，可在后台或 `.env` 中将 `ZBLOG_REAL_IP_HEADER` 设为 `CF-Connecting-IP` 或 `EO-Connecting-IP`。

---

## 命令行子命令

可执行文件 `zblog` 支持以下子命令（容器内可通过 `docker compose exec zblog /usr/local/bin/zblog <子命令>` 执行）：

```bash
zblog serve          # 启动 Web 与内置 SSG 服务（默认子命令）
zblog healthcheck    # 请求本机 /healthz 探针（Docker HEALTHCHECK 使用）
zblog rerender       # 使用当前 Markdown 与评论渲染规则批量重渲染历史数据
zblog refresh-seo    # 调用已配置的 AI 模型批量刷新文章 SEO/摘要/标签与 FAQ
zblog version        # 输出当前版本号（zblog 0.0.1）
```

`refresh-seo` 常用参数：
- `-published-only`：仅处理已发布文章
- `-only-empty`：仅补齐 `seo_title` 或 `seo_description` 为空的文章
- `-overwrite-summary`：允许用 AI 生成的非空摘要覆盖已有摘要
- `-append-faq`：正文尚无「常见问题」章节时自动追加 FAQ 并重渲染（配合 `-min-faq-runes` 控制最短字数）
- `-clean-unused-tags`：完成后清理孤立旧标签（默认开启）

---

## 持久化与备份迁移

全部运行态数据集中于单一数据目录 `/data`：

```text
/data
├── db/
│   └── zblog.db          # SQLite WAL 主库
├── config/
│   └── secret.key        # 32 字节本地 AES-256-GCM 加密主密钥（务必随库一同备份！）
├── uploads/              # 按 YYYY/MM 与 SHA-256 去重存储的上传媒体
├── www/                  # SSG 静态派生文件（删空重启后自动由数据库全量重建）
└── .tmp/                 # 上传/转码与原子写入临时区（启动自动清理）
```

- **备份与迁移**：只需备份 `/data/db/`、`/data/uploads/` 与 `/data/config/secret.key`（缺少原 `secret.key` 将无法解密数据库中已加密保存的 AI Key 与通知渠道密钥）。
- **宿主机目录挂载**：若在 `docker-compose.yml` 中改用 `./data:/data`，请提前赋予容器内非 root 用户 `10001:10001` 权限：

```bash
mkdir -p ./data && chown -R 10001:10001 ./data
```

---

## 目录结构

```text
.
├── cmd/zblog/            # 主程序入口、CLI 子命令（serve/healthcheck/rerender/refresh-seo）与 E2E 测试
├── internal/
│   ├── admin/            # 管理后台 REST API、草稿预览、Markdown ZIP 导入导出
│   ├── ai/               # OpenAI 兼容 SEO/GEO 摘要与 FAQ 生成客户端
│   ├── analytics/        # 真人/搜索引擎蜘蛛/AI 爬虫流量分类与聚合采集器
│   ├── auth/             # Argon2id 密码、会话管理、CSRF、登录限流与 AES-256-GCM 密钥封装
│   ├── comment/          # 内置两层楼层评论服务与安全渲染
│   ├── config/           # 环境变量加载、边界校验与目录初始化
│   ├── domain/           # 领域实体、纯函数校验规则、视图模型与跨模块接口契约
│   ├── indexnow/         # IndexNow 异步防抖批量推送器
│   ├── markdown/         # Goldmark + Chroma 代码高亮 + TOC 提取 + bluemonday 消毒
│   ├── media/            # 媒体上传校验、防图片炸弹检测与 cwebp 转码
│   ├── netutil/          # 安全出站拨号器（SSRF 私网拦截）
│   ├── notify/           # Telegram / 企业微信 / SMTP 多渠道异步通知服务
│   ├── owo/              # 泡泡与阿鲁表情包解析
│   ├── renderer/         # 主题模板渲染、JSON-LD 单 @graph 与 FAQ 识别
│   ├── ssg/              # L1/L2 双缓冲纯静态化引擎、压缩、Feed 与 llms.txt 生成
│   ├── stats/            # 阅读量与点赞内存聚合（30 分钟 IP 去重）
│   ├── storage/sqlite/   # SQLite WAL 存储层与事务实现
│   ├── user/             # 前台注册用户体系、邮箱验证码与站内通知
│   └── web/              # 中间件链、静态直出路由、公开 API 与 CSP 管理
├── migrations/           # 内嵌 SQLite 版本化数据库迁移脚本
├── themes/joe-lite/      # 内嵌精简 Joe 风格前台模板、原生 CSS/JS、SVG Sprite 与表情资产
├── web/admin/            # 内嵌管理后台极简 SPA 静态界面
├── Dockerfile            # 三阶段零 CGO scratch 极简镜像构建
├── docker-compose.yml    # 单容器编排配置
└── .env.example          # 环境变量配置模板
```

---

## 开发与测试

```bash
# 运行全仓库竞态检测单元测试与端到端测试
go test -race ./...

# 验证静态构建（零 CGO）
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=0.0.1" -o ./bin/zblog ./cmd/zblog
```

---

## 开源协议

本项目基于 [MIT License](./LICENSE) 开源。
