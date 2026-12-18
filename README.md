# gemini-web2api-go

**Gemini web → OpenAI-compatible API.** A self-hosted proxy that turns the free [gemini.google.com](https://gemini.google.com) web app into `/v1/chat/completions` — **no Google API key, no paid quota**. Single Go binary, real Chrome TLS fingerprint, cookie pool with automatic renewal, proxy pool, built-in admin dashboard, SQLite / MySQL / PostgreSQL. Image, music, canvas and video generation (`/v1/videos`) included. Models track the web app, **Gemini 4 Hydrogen** (any signed-in account), **4 Neon** and **4 Carbon** (formerly 4 Argon) (paid account) included.

<img src="docs/banner.svg" alt="gemini-web2api-go — Gemini web to OpenAI-compatible API, native Gemini API and MCP" width="100%">

[![Release](https://img.shields.io/github/v/release/zexadev/gemini-web2api-go?label=release)](https://github.com/zexadev/gemini-web2api-go/releases/latest)
[![Downloads](https://img.shields.io/github/downloads/zexadev/gemini-web2api-go/total?label=downloads)](https://github.com/zexadev/gemini-web2api-go/releases)
[![Stars](https://img.shields.io/github/stars/zexadev/gemini-web2api-go?style=flat&label=stars)](https://github.com/zexadev/gemini-web2api-go/stargazers)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![Go Version](https://img.shields.io/badge/go-1.21%2B-00ADD8.svg)](https://golang.org)
[![Docker](https://img.shields.io/badge/docker-distroless-blue)](Dockerfile)

中文 | [English](README_EN.md)

> 官方仓库：**[github.com/zexadev/gemini-web2api-go](https://github.com/zexadev/gemini-web2api-go)** —— 发版、issue、文档都在这里；各 fork 不由本仓维护。

把 Google Gemini 网页端反代成 OpenAI 兼容 API，同一端口还提供 Gemini 原生接口和 MCP 工具。**单二进制**，**零账号**（匿名可跑），**Chrome 146 真指纹**，**SQLite / MySQL / PostgreSQL**，自带**中文管理面板**。

---

## 目录

- [这是什么](#这是什么)
- [功能](#功能)
- [快速开始](#快速开始)
- [客户端接入](#客户端接入)
- [Gemini 原生接口](#gemini-原生接口)
- [MCP 工具](#mcp-工具)
- [管理面板](#管理面板)
- [模型](#模型)
- [配置](#配置)
- [Cookie（可选）](#cookie可选)
- [代理池（白嫖路线核心）](#代理池白嫖路线核心)
- [指纹模拟](#指纹模拟)
- [隐私](#隐私)
- [OpenAI 协议覆盖](#openai-协议覆盖)
- [项目结构](#项目结构)
- [限制](#限制)
- [故障排查](#故障排查)
- [常见问题（FAQ）](#常见问题faq)
- [Star History](#star-history)
- [致谢](#致谢)
- [License](#license)
- [友情链接](#友情链接)

## 这是什么

把这种调用：
```
[OpenAI SDK / Cherry Studio / Cursor / dify / newapi / ...]
    ↓ http://localhost:8083/v1/chat/completions
[gemini-web2api-go]
    ↓ 逆向 gemini.google.com 网页协议
[Google Gemini 网页端]
```

不是 Google 官方 API（[generativelanguage.googleapis.com](https://generativelanguage.googleapis.com)）的二次封装——**直接反代浏览器协议**，所以**不需要 Google API Key、不需要付费配额**。

### 和同类项目的区别

常被拿来比较的是 Python 版 [Sophomoresty/gemini-web2api](https://github.com/Sophomoresty/gemini-web2api)、Python 库 [HanaokaYuzu/Gemini-API](https://github.com/HanaokaYuzu/Gemini-API) 和 [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI)。按各自 README（2026-11-03）对照，只列能从 README 核实的差异：

| | gemini-web2api-go（本仓） | Sophomoresty/gemini-web2api | HanaokaYuzu/Gemini-API | CLIProxyAPI |
|---|---|---|---|---|
| 上游 | gemini.google.com 网页协议，不要 API key | 同左 | 同左 | 官方 Gemini API / AI Studio / Gemini CLI / Antigravity 等渠道的账号（OAuth / API key） |
| 形态 | Go 单二进制，distroless 容器镜像 | Python 单文件 | Python 库（在代码里 import）+ CLI | Go 服务 |
| 对外接口 | OpenAI 兼容 + Gemini 原生 + `/v1/videos` + MCP 工具 | OpenAI 兼容 + Gemini 原生 | Python API，不提供 HTTP 服务 | OpenAI / Gemini / Claude 兼容 |
| 多账号 | Cookie 池轮转、自动续期、每个账号粘住自己的出口 | 单个 cookie 文件（`cookie_file` + `auth_user`） | 单组 cookie，后台自动续期 | 多账号负载均衡 |
| 出口 IP | 代理池：熔断、轮转，每个代理是独立限流槽 | 单个代理 | 单个代理 | —（走官方 API 额度） |
| 静默降级 | `strict_model`：降级回答不算成功，换号重试，全池降级回 `429` | README 注明免费号请求 Pro 会落到 Flash | README 未提 | —（走官方 API 额度） |
| 管理面板 | 内置 | README 未提 | README 未提 | 配套项目 CPAMC，另装 |
| Gemini 4 Neon / 4 Carbon（原 4 Argon） | 付费号 cookie 可用 | README 未提 | 模型按账号动态发现，README 未点名 | 有，取决于渠道 |

## 功能

**接口**
- OpenAI 兼容：`/v1/chat/completions`、`/v1/models`、`/v1/responses`、`/v1/audio/transcriptions`、`/v1/audio/translations`
- Anthropic 兼容：`/v1/messages`、`/v1/messages/count_tokens`（Claude Code / Anthropic SDK；支持文本、图片、文档、tool_use/tool_result、SSE）
- OpenAI Images API：`/v1/images/generations`、`/v1/images/edits`（底层复用 `gemini-image`）
- OpenAI Files API：`/v1/files` 上传/查询/下载/删除，`file_id` 可在附件里引用；设置环境变量 `FILES_TTL_HOURS` 可自动清理过期文件（默认不清理）
- Gemini 原生格式：`/v1beta/models/{model}:generateContent` / `:streamGenerateContent`，Google SDK 和网关的 Google provider 直接能用，含 function calling（见 [Gemini 原生接口](#gemini-原生接口)）
- `/v1/videos`：OpenAI(Sora) 形状的异步视频生成——`POST` 建任务、`GET /v1/videos/{id}` 轮询、`GET /v1/videos/{id}/content` 下 MP4（要登录态 Pro 号）
  - 图生视频：`input_reference`（首帧），可以是 data/http(s) URL、`{"image_url": …}`，或 multipart 文件（OpenAI SDK 的形状）
  - `size`（`1280x720` / `720x1280`）或 `aspect_ratio`（`16:9` / `9:16`）
  - `POST /v1/videos/{id}/extend` `{"prompt": "接下来发生什么"}`：在原视频所在的 Gemini 会话里续写（同一账号），返回加长后的完整 MP4。需要 `temporary_chat` 和 `auto_delete_conversation` 都关着（会话要留在账号里）
  - 失败立即给出原因：`video_quota_exhausted`（所有账号的视频额度都用完了，见下）、`video_refused: <Gemini 的回复>`（Gemini 用文字回答而不是生成视频）
  - 视频额度换号：某个账号视频额度用完后，新视频会跳过它直到额度重置；任务落到这样的账号时会在同一个任务里换下一个账号。所有账号都在冷却时，`POST /v1/videos` 直接回 `429`（`code: video_quota_exhausted`，带 `Retry-After`），进行中的任务以 `retry_after=N`（距最早重置的秒数）失败
  - `GET /admin/api/video-quota`（管理接口）：每个账号滚动 5 小时窗口内的视频用量、状态和重置时间，读取各账号自己的 Gemini 历史（只读；拒绝消息里带 Google 的重置时间时用它，否则按首个视频 + 5 小时估算）。每次刷新每个号约 2 + N 次上游请求（N = 近几小时有更新的会话数，没变的走缓存），走代理池、计入单 IP 预算，别频繁轮询。开着 `temporary_chat` 或 `auto_delete_conversation` 时本服务生成的视频不在历史里，计数会偏少（响应里有 `history_incomplete` 提示）
  - `GET /admin/api/quota`（管理接口）：每个启用账号在网页用量页（gemini.google.com/usage）上看到的真实额度，数据来自 Google 自己（rpc `jSf9Qc`）。`window` 为 `5h` / `weekly` 时带剩余、满额、已用比例 / 百分比和重置时间；`overage_credits` 是额度用完后可用的 AI 积分（只给余额），没见过的类型标 `unknown`，这两种只给余额和原始数组 `raw`。Workspace 号 Google 不报用量，`tier` 为 `-1` 并带 `error`。每次调用实时查询、不缓存，每个号 1 次上游请求，走代理池、计入单 IP 预算；单个号查失败只在那一项带 `error`
- 真流式：上游每出一帧就转发增量，`/v1/chat/completions`、`/v1/responses`、带 `tools` 的请求都是（工具调用块收完整再发）
- Bearer token / `x-api-key` / `x-goog-api-key` 鉴权，key 可在面板轮换
- `usage` 用 tiktoken 算，`reasoning_tokens` 单列不计入 `completion_tokens`

**模型**
- 匿名可用 `gemini-3.6-flash`、`gemini-3.5-flash-lite`，含联网搜索（匿名下 `gemini-3.6-flash` 走网页的 Auto，由 Gemini 按问题分到 4 Hydrogen 或 3.5 Flash-Lite，见[模型](#模型)）
- `gemini-4-hydrogen` 挂任意 Google 账号 cookie 可用（免费号也行）
- `gemini-4-neon`（接替 3.1 Pro）、`gemini-4-carbon`（原 4 Argon）要付费 / Ultra 账号的 cookie
- 各模型都有 `-thinking` 版（扩展思考），挂 cookie 后可用
- 老名字 `gemini-3.1-pro`、`gemini-4-argon` 照样能用，分别落到 4 Neon 和 4 Carbon
- 响应里记录服务端**实际**用了哪个模型，被静默降级一眼可见

**不被拦 / 跑得久**
- utls 模拟 Chrome 146 真 TLS 指纹，不是 SDK 默认握手
- 每个出口 IP 独立限流：并发 / RPM / RPH 三档
- 代理池：运行时增删改、失败熔断、轮转调度，每个代理是独立限流槽
- Cookie 池：多个 Google 账号按最久未用优先轮转，自动续期 + 保活，每个账号粘住自己的出口

**运维**
- 单二进制，交叉编译 6 平台；容器镜像基于 distroless
- SQLite 持久化：30 天请求明细 + 永久聚合统计（可选 MySQL / PostgreSQL，设 `SQL_DSN` 即可）
- 中文管理面板：概览 / 请求记录 / 代理池 / Cookie 池 / 设置 / 关于，配置改完即时生效，有新版本时顶栏提示
- **prompt 和回复内容永不入库**，只存元数据（长度、耗时、模型、状态）

## 快速开始

### 下载二进制（最省事）

[Releases](https://github.com/zexadev/gemini-web2api-go/releases) 里挑对应平台的下载，
不用 Go、不用 Docker，单个文件就是全部：

```bash
chmod +x gemini-web2api-go_*
./gemini-web2api-go_* --port 8083 --admin-token your-admin-token
```

数据默认落在 `./data/gemini.db`，换位置加 `--db /your/path.db`。

想用 MySQL / PostgreSQL，设 `SQL_DSN` 环境变量即可（不设就是 SQLite，无需改动）：

```bash
# MySQL（也接受 go-sql-driver 原生 user:pass@tcp(host:3306)/dbname）
SQL_DSN="mysql://user:pass@host:3306/dbname"
# PostgreSQL
SQL_DSN="postgres://user:pass@host:5432/dbname?sslmode=disable"
```

建表自动完成，三种库共用同一套 schema。单机就用默认 SQLite 最省事，多实例共享一个池子才需要 MySQL/PG。

### Docker（不用源码）

```bash
docker run -d --name gemini-web2api \
  -p 127.0.0.1:8083:8083 \
  -v "$PWD/data:/data" \
  -e ADMIN_TOKEN=your-admin-token \
  ghcr.io/zexadev/gemini-web2api-go:latest
```

用 compose 的话把 `docker-compose.yml` 单独下下来就行，也不用 clone：

```bash
curl -O https://raw.githubusercontent.com/zexadev/gemini-web2api-go/main/docker-compose.yml
ADMIN_TOKEN=your-admin-token docker compose up -d
```

### 从源码跑

装了 Go 就不必绕 Docker：

```bash
git clone https://github.com/zexadev/gemini-web2api-go
cd gemini-web2api-go
go build -o gemini-web2api-go .
./gemini-web2api-go --port 8083 --admin-token your-admin-token
```

改了代码想用容器跑，把 `docker-compose.yml` 里 `build:` 那两行的注释去掉，再 `docker compose up -d --build`。

启动后会看到 banner：

```
gemini-web2api-go v4.33.0
  Listening:   http://0.0.0.0:8083
  Base URL:    http://localhost:8083/v1
  API key:     sk-gemini-XX...XXXX  (mutable in admin UI)
  Admin UI:    http://localhost:8083/admin  (token auth)
  DB:          ./data/gemini.db
  Models:      [gemini-3.5-flash-lite gemini-3.6-flash]
  Cookie:      none (anonymous)
  Proxy:       none (direct)
  Impersonate: chrome_146
  Tokenizer:   tiktoken o200k_base
  Per-IP 限流: 并发=5 / RPM=30 / RPH=80
  Retry:       3x / 2s
```

首次启动会自动生成 API key（banner 里是打码的，完整值在管理面板「设置」页）。

### 注册系统服务（可选）

不想每次手动开终端的话，仓库自带服务安装脚本：

```bash
# macOS (launchd) / Linux (systemd)，默认用户级服务
scripts/install-service.sh --binary "$(pwd)/gemini-web2api-go" \
  --config ~/.config/gemini-web2api/config.json
scripts/install-service.sh --status
scripts/install-service.sh --uninstall

# 系统级（需 sudo）：macOS 是 LaunchDaemon（开机即启动），Linux 是 system 单元
sudo scripts/install-service.sh --system --binary /usr/local/bin/gemini-web2api-go \
  --config /etc/gemini-web2api/config.json --data-dir /var/lib/gemini-web2api

# 只打印生成的 plist / unit，不安装
scripts/install-service.sh --dry-run

# Windows（管理员 PowerShell，注册为开机启动的计划任务）
.\scripts\install-service.ps1 -Binary .\gemini-web2api-go.exe
```

- 缺少 `config.json` 时会从 `config.example.json` 复制一份到目标路径（权限 600）；记得填 `admin_token`。
- 日志写进数据目录下的 `gemini-web2api.log`；macOS 用户级 LaunchAgent 在登录后启动，需要开机未登录就运行请用带 `--system` 的 LaunchDaemon。
- 具体参数见 `scripts/install-service.sh --help`；Windows 脚本支持 `-Status` / `-Uninstall` / `-DryRun`。

二进制本身也带了这些命令（不需要脚本）：

```bash
gemini-web2api-go service install --config ~/.config/gemini-web2api/config.json
gemini-web2api-go service status
gemini-web2api-go service uninstall

gemini-web2api-go update --check          # 检查最新 release
gemini-web2api-go update --apply --restart --service-label <label>  # 校验 SHA256SUMS.txt、备份旧二进制并重启服务

gemini-web2api-go import-cookies --browser auto       # 从本机 Chrome/Firefox 读取 Gemini 登录 cookie 并同步到面板 Cookie 池
gemini-web2api-go print-client-config --format all    # 输出 OpenCode / Codex / Claude Code / Cursor / MCP 配置
gemini-web2api-go healthcheck                          # GET / 并检查 {"status":"ok"}，供监控/Docker HEALTHCHECK 使用
```

**自动更新**：在 `config.json` 设 `"auto_update": true`（或环境变量 `AUTO_UPDATE=1`）后，进程启动 2 分钟后首次检查、之后每 6 小时检查 GitHub release；发现新版会下载、校验 `SHA256SUMS.txt`、备份旧二进制为 `.bak`、原子替换并退出，由 launchd/systemd（KeepAlive/Restart=always）拉起新进程。必须配合服务管理器使用；不建议手动前台运行时开启（会直接退出）。Windows 不支持替换正在运行的 exe，请手动下载。

### 调用

```bash
curl http://localhost:8083/v1/chat/completions \
  -H "Authorization: Bearer sk-gemini-..." \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gemini-3.6-flash",
    "messages": [{"role": "user", "content": "Hello!"}]
  }'
```

OpenAI Python SDK 也直接能用：

```python
from openai import OpenAI
client = OpenAI(
    base_url="http://localhost:8083/v1",
    api_key="sk-gemini-..."  # admin 面板里看
)
resp = client.chat.completions.create(
    model="gemini-3.6-flash",
    messages=[{"role": "user", "content": "解释量子纠缠"}]
)
print(resp.choices[0].message.content)
```

Windows PowerShell 下 `curl` 是 `Invoke-WebRequest` 的别名，会把 JSON 引号重新解释，要用
`curl.exe` 加 `--%`：

```powershell
curl.exe --% http://127.0.0.1:8083/v1/chat/completions -H "Content-Type: application/json" -H "Authorization: Bearer sk-gemini-..." -d "{\"model\":\"gemini-3.6-flash\",\"messages\":[{\"role\":\"user\",\"content\":\"Hello!\"}]}"
```

> 跑通了？顺手点个 ⭐。GitHub 的 topic 页按 star 排，这是别人找到这个项目的主要入口。有问题或想法开 issue；在 fork 里改好的功能，欢迎提 PR 回来。

## 管理安全与备份

- 可选管理员 TOTP 二次认证：配置 `admin_totp_secret`（或环境变量 `ADMIN_TOTP_SECRET`）；`gemini-web2api-go totp` 生成密钥/当前验证码/otpauth URL；登录页有 TOTP 输入框。
- 会话管理与审计：管理面板新增「会话与审计」页；`GET /admin/api/sessions` 列出有效会话，`DELETE /admin/api/sessions`（可带 `?id=` 哈希 ID）撤销单个或除当前外的会话。
- 审计日志：`GET /admin/api/audit?limit=100`（登录成功/失败、退出、会话撤销）。
- `gemini-web2api-go backup [--output DIR] [--keep N]` / `restore --from DIR --yes`：SQLite 在线快照 + 配置备份/恢复；非 SQLite `SQL_DSN` 部署不支持。
- MCP 新增 `transcribe_audio` 工具（base64 音频 → 文本）。

## 客户端接入

任何 OpenAI 兼容客户端（Cherry Studio / ChatBox / Open WebUI / dify / Cursor / …）都是同一套填法：

| 字段 | 值 |
|---|---|
| Base URL / API 地址 | `http://localhost:8083/v1`（部分客户端只要 `http://localhost:8083`，会自己拼 `/v1`） |
| API Key | 管理面板「设置」页里的那个 `sk-gemini-…` |
| 模型 | `gemini-3.6-flash` |

**newapi / one-api 建渠道**：类型选 OpenAI，Base URL 填 `http://localhost:8083`（跟 newapi 同在
docker 里就写 `http://host.docker.internal:8083` 或容器名），密钥填 API key，模型填
`gemini-3.6-flash,gemini-3.5-flash-lite`。

**Codex CLI** 走 `/v1/responses`，把 base url 指到 `http://localhost:8083/v1` 即可。

**Google 格式的客户端**（`google-genai` SDK、网关的 Google provider）走 `/v1beta`，见下面的
[Gemini 原生接口](#gemini-原生接口)。Gemini CLI 没实测过。

另有一个不鉴权的健康检查 `GET /`，返回 `{"status":"ok","version":…,"models":[…]}`，给探活用。

### 原生文件附件

Chat Completions 支持 `file`，Responses 支持 `input_file`。文档（如 PDF、Word、Excel、PowerPoint）、文本/代码、压缩包及音频均保留原始字节和文件名，通过 Gemini 上传接口发送；不提取、转码或拼入正文。网关不再按文件扩展名拒绝输入，具体格式能否分析由 Gemini 决定。需要登录账号。支持原始 base64 或 base64 data URL；可选 `mime_type`，未声明时按文件名及内容推断。`file_id` / `file_url` 尚不支持。

本地 JSON 输入限制：每个请求最多 10 个附件（图片、视频、文件和音频合计，跨消息计算），解码后的附件合计最多 50 MiB，单个 `file` 最多 50 MiB。最新一条消息里的附件超限会报错；历史消息里的附件（每轮都跟着重传）凑起来超限时，从新往旧保留，最早的丢掉，不报错。原有 `image_url` / `video_url` 分别沿用单张 12 MiB / 单个视频 50 MiB 上限；这些是网关限制，Gemini 的账号、格式及上下文限制仍适用。Chat 也支持 `input_audio: {format: "wav" | "mp3", data: "<base64>"}`。

Gemini 格式接口的 `inlineData` 支持通用文件 MIME 类型，可选 `displayName` 保留文件名，缺省时按 MIME 生成文件名。非图片/视频的远程 `fileData` 请改传 `inlineData`；本项目没有实现 Google Files API。

```json
{"model":"gemini-4-neon-thinking","messages":[{"role":"user","content":[
  {"type":"text","text":"Read the attached source and template."},
  {"type":"file","file":{"filename":"source.txt","file_data":"data:text/plain;base64,aGVsbG8="}},
  {"type":"file","file":{"filename":"template.md","file_data":"data:text/markdown;base64,IyBUZW1wbGF0ZQ=="}}
]}]}
```

Responses: `{"type":"input_file","filename":"source.txt","file_data":"data:text/plain;base64,aGVsbG8="}`.

## Gemini 原生接口

同一个端口也说 Google Gemini API 的格式，给只认 Google 格式的客户端用（Google 的 `google-genai` SDK、
Bifrost 等网关的 Google provider）：

| 路径 | 说明 |
|---|---|
| `POST /v1beta/models/{model}:generateContent` | 非流式 |
| `POST /v1beta/models/{model}:streamGenerateContent` | 真流式；带 `?alt=sse`（SDK 默认）回 SSE，不带回 JSON 数组 |
| `POST /v1beta/models/{model}:countTokens` | 本地 tiktoken 估算 |
| `GET /v1beta/models`、`GET /v1beta/models/{model}` | 模型清单，跟 `/v1/models` 同一份 |
| `POST /v1/models/{model}:generateContent` 等 | 上面三个动作的 `/v1` 写法，同一套处理。`google-genai` 3.x 配自定义 `base_url` 时默认走 `/v1` |

- **鉴权**：API key 放 `x-goog-api-key` 头或 `?key=` 参数（SDK 默认这么带），`Authorization: Bearer` 也认。
- **模型名**用本项目的（`gemini-3.6-flash`、`gemini-4-hydrogen` 等，见[模型](#模型)），不是官方 API 的 `gemini-2.5-flash` 那些。
- **function calling**：`tools[].functionDeclarations`、`toolConfig.functionCallingConfig`（`AUTO` / `ANY` / `NONE`、
  `allowedFunctionNames`）、历史里的 `functionCall` / `functionResponse` 都认，模型的调用以 `functionCall` part 返回，
  SDK 的自动函数调用也能用。底下跟 OpenAI 接口是同一套 prompt 级实现，限制也一样（见[协议覆盖](#openai-协议覆盖)
  里 Function calling 那一行）。
- **思考**：带 `generationConfig.thinkingConfig.includeThoughts: true` 时，思考摘要以 `thought: true` 的 part 返回
  （只有会出思考链的模型才有）。
- **图片 / 视频输入**：`inlineData`，或 `fileData` 填 http(s) 链接，需要 cookie。没有 Files API，`files/…` 形式的
  `fileUri` 和其它类型（PDF、音频）回 400。
- **生图 / 音乐**：用 `gemini-image` / `gemini-music` 时，产物以 `inlineData` part 返回。
- `generationConfig` 里的采样参数（`temperature`、`maxOutputTokens` 等）收下即忽略；`candidateCount` > 1 回 400。
- 错误体是 Google 的形状 `{"error":{"code","message","status"}}`，状态码跟 OpenAI 接口一致。

```python
from google import genai
from google.genai import types

client = genai.Client(api_key="sk-gemini-...",
                      http_options=types.HttpOptions(base_url="http://localhost:8083"))
print(client.models.generate_content(model="gemini-3.6-flash", contents="Hello!").text)
```

## 音频转写 / 翻译

复用同一套音频附件上传（需要登录态）：

- `POST /v1/audio/transcriptions`：OpenAI 形状 multipart `file`，支持 `model`（Whisper 别名会映射到当前默认 Gemini 模型，也可直接传 `gemini-*`）、`language`、`prompt`、`response_format`（`json` / `text` / `verbose_json` / `srt` / `vtt`）。
- `POST /v1/audio/translations`：同样的参数，翻译成英文。
- `GET /v1/audio/transcriptions/stream`：WebSocket 分段转写（不是 Gemini Live）。客户端发送 `{"type":"audio.chunk","data":"<base64 PCM16 little-endian mono>"}`，可用 `session.update` / `audio.commit` / `audio.end`；服务端按静音/最长时长切段，发送 `transcript.segment` 和最终的 `session.done`。沉默阈值、最大段长、采样率可通过查询参数或 `session.update` 调整。没有实时音频输出，也没有逐词时间戳。

```bash
curl http://localhost:8083/v1/audio/transcriptions \
  -H "Authorization: Bearer sk-gemini-..." \
  -F file=@speech.wav -F model=whisper-1 -F language=en
```

## MCP 工具

除了 OpenAI 接口，同一个进程、同一个端口还挂了一个 **MCP server**，在 `/mcp` 上，
把 Gemini 网页端的**联网搜索**、**生图**、**音乐**、**视频**暴露成工具，让 Claude Desktop /
Claude Code / Cursor 这类 MCP 客户端直接调用。

不用单独起进程、不用额外部署——起了后端就有。传输是 HTTP（Streamable HTTP），
所以远程客户端连 URL 就能用，复用后端的账号池 / 代理池 / 限流。搜索匿名即可，生图 / 音乐 / 视频要配 cookie（视频要付费号）。

**客户端配置**（以 Claude Desktop 的 `claude_desktop_config.json` 为例）：

```json
{
  "mcpServers": {
    "gemini-search": {
      "url": "http://你的服务器:8083/mcp",
      "headers": { "Authorization": "Bearer sk-gemini-你的key" }
    }
  }
}
```

- `url` 指向后端的 `/mcp`；本机跑就是 `http://localhost:8083/mcp`。
- `Authorization` 填 OpenAI 接口那把同样的 API key（面板「设置」页里看）。
- Claude Code：`claude mcp add --transport http gemini-search http://localhost:8083/mcp --header "Authorization: Bearer sk-gemini-你的key"`。

| 工具 | 参数 | 返回 |
|---|---|---|
| `web_search` | `query` | Gemini 联网查证后的答案，末尾附 `Sources:` 来源清单 |
| `generate_image` | `prompt`，可选 `image_urls`（参考图，data: 或 http(s) 链接） | 图片（MCP `image` 内容） |
| `generate_music` | `prompt` | 约 30 秒音乐（MCP `audio` 内容；上游给的不是 `audio/*` 时用 embedded resource） |
| `create_video_task` | `prompt`，可选 `size`（`1280x720` / `720x1280`）、`input_reference`（首帧） | 任务 id，跟 `/v1/videos` 是同一套任务 |
| `get_video_status` | `id`，可选 `include_video` | 任务状态；完成且 `include_video=true` 时附上 MP4（embedded resource，几 MB） |

产物用 MCP 原生的媒体内容类型返回（base64 在 `data` / `blob` 字段，带 `mimeType`），不写进文本，
支持的客户端会当附件渲染。读取指定 URL 的 `url_context` 暂未做。

## 管理面板

`http://localhost:8083/admin`，用 `--admin-token` 登录。

面板支持**简体中文 / English**，首次打开默认跟随浏览器/系统语言（读取 `navigator.languages`，`zh*` → 简体中文，其它 → English），右上角（登录页也有）可以切换并记住选择。语言表在 `index.html` 的 `LOCALE_REGISTRY` 里，新增语言只需加词典；登录失败会按 IP 限流，基于 Cookie 的管理写操作会校验同源 `Origin` 防 CSRF（Bearer/扩展请求不受影响）。

- **概览** — 24h KPI + 请求量/P50 延迟双轴趋势图 + 模型/代理分组统计 + IP 限流用量 + 一键连通性诊断
- **请求记录** — 明细列表（仅元数据，无 prompt/response 内容），状态/模型筛选 + 分页
- **代理池** — 运行时增删改 + 启用/禁用 + 失败次数熔断（每代理是独立 IP slot）
- **Cookie 池** — 导入多个 Google 登录态账号，请求按**最久未用优先**自动轮转。每个账号一键「检测」是否仍是登录态，**失效的账号标红提示重导**；自动换发 `__Secure-1PSIDTS` + 每 10 分钟保活；每个账号粘住自己的出口；浏览器里登了多个 Google 号时，用「账号序号」指定用哪一个。列表只显示脱敏摘要（cookie 数 / 关键项 / SAPISID 末 4 位 / 失败次数）
- **系统日志** — 最近的服务日志（内存环形缓冲，不落盘），可按级别筛选、复制；接口 `GET /admin/api/logs?format=text&tail=100`
- **设置** — 运行时配置表单（保存即生效）+ API Key 轮换 + 部署期配置只读展示
- **关于** — 当前版本 / 最新版本 + 手动检查更新；有新版时列出更新说明、Docker 升级命令和各平台二进制下载链接（不会自动替换二进制，升级仍由你来做）

面板前端是单个 HTML，Chart.js 随二进制 embed，**不走 CDN**——内网/离线部署也能开。

**反代到子路径不用额外配置**：面板里的地址全是相对的，把 `https://example.com/gemini/`
转发到本服务的 `/` 就能用 `https://example.com/gemini/admin` 打开。（访问不带尾斜杠的
`/admin` 会 301 到 `admin/`——相对地址按文档 URL 的目录解析，两种形式差一层，统一一下
才不会解析错。）

## 模型

模型跟着 Gemini 网页端的模型选择器走（清单来自 `batchexecute?rpcids=otAQ7b`）。2026-11 上游换了一轮：
付费号的选择器里现在是 **Auto（3.5 Flash-Lite）/ 4 Hydrogen / 4 Neon / 4 Carbon**。4 Neon 接替了 3.1 Pro 的位置，
4 Carbon 是 4 Argon 改名而来，3.6 Flash 没了。2026-11-30 网页又改版，免费号和匿名的选择器只剩一个「Auto」。
实测各身份实际拿到的模型（2026-11-19 / 11-30）：

| 身份 | Flash 路由（`gemini-3.6-flash` / `gemini-4-hydrogen`） | `gemini-4-neon` | `gemini-4-carbon` |
|---|---|---|---|
| 匿名 | `gemini-3.6-flash` 走 Auto：按问题分到 4 Hydrogen 或 3.5 Flash-Lite；`gemini-4-hydrogen` 不暴露 | 不暴露 | 不暴露 |
| 免费号 cookie | **4 Hydrogen**（思考版没有 High 档） | 未验证（11-17 免费号请求会卡到超时） | 降级成 4 Hydrogen |
| 付费 / Ultra 号 cookie | **4 Hydrogen**（思考版是 High 档） | **4 Neon** | **4 Carbon** |

匿名和登录态下同一个请求参数拿到的模型不同，本项目按有没有带 cookie 自动换参数。`gemini-3.5-flash-lite` 匿名时
固定是 3.5 Flash-Lite；挂免费号 cookie 时实际回的是 4 Hydrogen，想要 Flash-Lite 又池里有号，可以开「匿名优先」（`anon_first`）。

| 模型 | 描述 |
|---|---|
| `gemini-3.6-flash` | 默认。匿名时走网页的 Auto（按问题分到 4 Hydrogen 或 3.5 Flash-Lite），挂 cookie 后实际是 4 Hydrogen |
| `gemini-3.5-flash-lite` | 极速、轻量。挂免费号 cookie 时实际是 4 Hydrogen |
| `gemini-4-hydrogen` | 4 Hydrogen，**要配 cookie**（免费号也行） |
| `gemini-3.8-flash` | 旧名称，跟 `gemini-4-hydrogen` 同一条路由。`gemini-3.7-flash` 仍为别名 |
| `gemini-4-carbon` | 4 Carbon（最复杂的任务，上游从 4 Argon 改名而来），**要付费/Ultra Gemini 账号的 cookie**（免费号会被换成 4 Hydrogen）|
| `gemini-4-argon` | 旧名称，跟 `gemini-4-carbon` 同一条路由 |
| `gemini-4-neon` | 4 Neon（深度分析，接替原 3.1 Pro 的位置），**要付费/Ultra Gemini 账号的 cookie** |
| `gemini-3.1-pro` | 旧名称，跟 `gemini-4-neon` 同一条路由 |
| `gemini-3.6-flash-thinking` | Flash 路由开扩展思考，**要配 cookie** |
| `gemini-3.5-flash-lite-thinking` | 3.5 Flash-Lite 开扩展思考，**要配 cookie** |
| `gemini-4-hydrogen-thinking` | 4 Hydrogen 扩展思考，付费号是 High 档、带 `reasoning_content`；免费号只有普通档。**要配 cookie** |
| `gemini-3.8-flash-thinking` | 旧名称，同 `gemini-4-hydrogen-thinking`（`gemini-3.7-flash-thinking` 为别名）|
| `gemini-4-neon-thinking` | 4 Neon 开扩展思考。**目前拿到的是普通档**，原因同 Carbon（见下）。**要付费/Ultra 号 cookie**。`gemini-3.1-pro-thinking` 为旧名称 |
| `gemini-4-argon-thinking` | Carbon 开扩展思考。**目前拿到的是普通档**：让 Carbon 不卡住的那个请求参数会关掉思考档，两者暂时不能兼得。**要付费/Ultra 号 cookie** |
| `gemini-4-argon-thinking-medium` | Carbon 的中等思考档（上游 Medium，不带 `reasoning_content`），**要付费/Ultra 号 cookie**（请求里同样带着上一条说的参数，中档还生不生效没验证）|
| `gemini-image` | 生图（Nano Banana），产物 base64，**要配 cookie** |
| `gemini-gif` | 动图（GIF，640×360，异步约 30-60 秒），产物 base64，**要配 cookie**（只在付费号上测过）|
| `gemini-music` | 音乐（Lyria，约 30 秒），产物 base64，**要配 cookie** |
| `gemini-canvas` | 画布，生成交互 HTML 文档（内联返回 ```html 块），**要配 cookie** |
| `gemini-video` | 生视频（异步，几十秒~几分钟），产物 base64 MP4，**要 Pro/付费号**；免费号被上游内容政策拒 |

启用 `strict_model` 后，上游改名前后的两个名字互认：`gemini-3.6-flash` / `gemini-3.8-flash` 接受 `4 Hydrogen`，
`gemini-4-argon` 接受 `4 Carbon`，`gemini-4-carbon` 也接受 `4 Argon`，`gemini-3.1-pro` 和 `gemini-4-neon` 互认 `3.1 Pro` / `4 Neon`；显式请求 `gemini-4-hydrogen` 只接受 `4 Hydrogen`。
匿名请求 `gemini-3.6-flash` 被 Auto 分到 3.5 Flash-Lite 时，开着 `strict_model` 会被判成降级；挂免费号 cookie 请求
`gemini-3.5-flash-lite` 回的是 4 Hydrogen，同样会被判成降级。
Hydrogen 仅提供网页端普通档和扩展/High 档，不提供官方 API 的 `xhigh`。

没配 cookie 时 `/v1/models` 只返回 `gemini-3.6-flash` 和 `gemini-3.5-flash-lite`，选要登录的模型会直接报错并说明
原因。因为匿名请求它们必然被静默降级成 3.5 Flash-Lite——与其让客户端拿到一个
"成功但其实不是那个模型"的回复，不如在选型时就失败。

`-thinking` 是网页 UI 上「扩展思考」的开关，跟模型正交——每个模型都能开，
不是额外的模型。服务端回报的名字会带 `High`（如 `4 Hydrogen High`，上游早期叫 `Extended`），
思考链明显变长。
**只在登录态生效**：匿名请求带上这个开关会被服务端静默忽略，所以没 cookie 时不暴露。

**也可以不换模型名，用客户端自带的思考强度参数切**：`/v1/chat/completions` 的 `reasoning_effort`、`/v1/responses` 的
`reasoning.effort`、Gemini 原生接口的 `generationConfig.thinkingConfig.thinkingLevel` / `thinkingBudget`。

| 参数值 | 效果 |
|---|---|
| `none` / `minimal` / `low`，`thinkingBudget: 0` | 用普通版（请求的是 `-thinking` 名也切回普通版） |
| `high` / `xhigh`，`thinkingBudget` 为正数 | 用 `-thinking` 版 |
| `medium`、没传、`thinkingBudget: -1` | 不改，按模型名 |

`medium` 不映射到上游的中档：它是 OpenAI 的默认值，有的客户端什么都没选也会发；中档在 Hydrogen 上也还没验证。
没有 `-thinking` 版的模型（如 `gemini-4-carbon`、媒体模型）和匿名请求会忽略这些参数。返回的 `model` 仍是请求里写的名字。
Neon / Carbon 传 `high` 目前跟用 `-thinking` 名一样，拿到的是普通档（原因见下文「能用 Gemini 4 Carbon（原 4 Argon）吗？」）。
Codex CLI 对这类模型名默认不带 effort，只有在配置里设了 `model_reasoning_effort` 才会带上。

旧的 `gemini-3.5-flash`、`gemini-3.5-flash-thinking`、
`gemini-3.5-flash-thinking-lite`、`gemini-auto`、`gemini-flash-lite` **已移除**
（传了会返回 400）——它们在服务端没有对应条目，留着只会让人以为有五种不同
的模型可选。

> **`@think=N` 已废弃。** 该后缀写进请求的 `inner[17]`，一直被当作"思考深度"，
> 但抓包证明它是**会话内的轮次索引**（首轮 `[[0]]`，带会话 id 的第二轮 `[[1]]`，
> 逐轮递增），跟思考深度无关，所以这个参数从来没有生效过。后缀仍被接受但直接忽略，不影响路由。

### 思考链（reasoning_content）

开扩展思考的模型（如付费号上的 `gemini-4-hydrogen-thinking`）回答前会先输出一段自己的推理过程，本项目把它按事实标准的
`reasoning_content` 字段暴露出来，newapi、Cherry Studio、ChatBox 等客户端会渲染成
可折叠的「思考过程」。普通档不产出思考链，太简单的问题即使开了思考也可能没有，此时不会出现这个字段。

非流式：

```json
{"choices":[{"message":{
  "role":"assistant",
  "content":"The core rule of this classic puzzle is...",
  "reasoning_content":"**Defining the Constraints**

I've successfully defined..."
}}],
 "usage":{"prompt_tokens":26,"completion_tokens":337,"reasoning_tokens":77,"total_tokens":363}}
```

流式按 `delta.reasoning_content` 推，且**思考块全部推完才开始推正文**（上游就是这个
顺序），客户端观感跟网页端一致。

`reasoning_tokens` **单独计数、不含在 `completion_tokens` 里**：思考链默认被客户端
折叠不展示，算进去等于让用户为看不见的输出买单（下游 newapi 按 `completion_tokens`
计费）。要计费的自己把两者相加。

### 已知的能力边界

匿名调用（不挂 cookie）拿到的是 3.5 Flash-Lite（默认模型走 Auto，有时会分到 4 Hydrogen）+ Gemini 自带的联网搜索。
要登录的模型匿名时被静默降级成 3.5 Flash-Lite，所以干脆不暴露。

挂上 cookie 额外解锁：**4 Hydrogen**、**扩展思考版（`-thinking`）**、**读图 / 读视频**、
**更长的上下文**（超长对话自动转成文本附件发，见下文），以及 **生图（`gemini-image`）**、**动图（`gemini-gif`）**、
**音乐（`gemini-music`）**、**画布（`gemini-canvas`）**、**生视频（`gemini-video`，要 Pro 号）**。

深度研究仍**未实现**（多步异步流程）。管理面板的「实际模型」列会把服务端实际用了哪个
模型标出来，降级一眼可见。

### 生图 / 音乐

`gemini-image`（Nano Banana）和 `gemini-music`（Lyria，约 30 秒）跟普通对话一样走
`/v1/chat/completions`，user 消息里写要画什么 / 要什么曲子。产物字节以 **base64
data URL** 放进返回的 `content`：图片是 `![image](data:image/png;base64,…)`、音频是
`[audio](data:audio/mpeg;base64,…)`。支持 markdown 的客户端能直接把图渲染出来；要存
文件就 decode 逗号后面那段 base64。

```bash
curl http://127.0.0.1:8083/v1/chat/completions \
  -H "Authorization: Bearer sk-gemini-..." -H "Content-Type: application/json" \
  -d '{"model":"gemini-image","messages":[{"role":"user","content":"画一只戴宇航员头盔的橘猫"}]}'
```

不转外链是有意的——Gemini 的产物链要带 cookie 才下得到，直接把链给客户端它打不开，
所以服务端下回字节再转 base64。产物的 base64 **不计进 `completion_tokens`**（否则一张图
上百万 token，下游按它计费就离谱了），只算模型附带的说明文字。都要登录态，没 cookie
时这俩模型不进 `/v1/models`。参数如 `size` / `n` 上游没有对应旋钮，传了会被忽略。

**要更大、更清楚的图**，在管理面板「设置」页打开 **生图下载原图/放大**（`image_upscale`）。
打开后照网页「下载」按钮那样取图：**Ultra 号**的图会放大到宽高各 2 倍（1376×768 → 2752×1536，
约 3-4.5MB）；**普通号**拿不到放大，但拿到的是没被重新压缩的原始文件（尺寸不变，约 0.8MB，
默认那张约 0.2MB）。每张图多一次请求，返回体积大几倍。取不到就退回默认那张，不会重新生成。

**动图**：`gemini-gif` 出 GIF（640×360，几十帧，1-5MB），用法跟 `gemini-image` 一样，user 消息里写要画什么；
消息里带一张图，就是让这张图动起来。返回的是 `![image](data:image/gif;base64,…)`。上游是异步生成的，一次要
30-60 秒。只在付费号上测过，免费号能不能出没验证。`gemini-image` 的提示词里写了
「GIF / 动图」时，上游也会改出动图，同样能取回；但开着临时对话（`temporary_chat`）时取不回，会直接报错，要动图请用
`gemini-gif`。

**上游出错时换模型出图**：Google 那边出故障时，`gemini-image` 会成批回「I encountered an error doing what you asked…」
这类出错话术（上游回报的模型还是 4 Hydrogen，没走到生图那一步），重试也救不回来。在「设置」里填上
**生图出错时改用**（`image_fallback_models`，逗号分隔，如 `gemini-4-carbon,gemini-4-neon`）后，遇到这种情况会按顺序
改用这些文本模型、在提示词前加 `Generate an image: ` 再发一次，由上游自己切到 Nano Banana 出图，返回格式跟
`gemini-image` 一样（多一段 `reasoning_content`）。只在付费号上换，并固定用刚才出错的那个号（免费号请求 Carbon / Neon
实际给的是 Hydrogen）；拒答、动图、已经开始往客户端输出的请求都不换；换过去回了文字却没出图，也算失败、接着换下一个。
每换一次多等约一分钟，多扣一条该模型的额度。默认留空（不换）。依据是 #134 提报人的实测（故障时段请求 Carbon 直接要图，
10/10 出图）。真实的上游出错没法按需造出来；换模型这一步在 Ultra 号上实测过：纯文字、带参考图各一次，都出了图
（45 / 65 秒），带参考图时是按原图改的。

**多轮上下文默认是把 `messages` 拼成单个 prompt 发的**（打开「设置」里的服务端多轮续接
`multi_turn` 后，认出是续接就只发新增消息、历史留在服务端，见[配置](#配置)）。拼接的代价是每轮重发全部历史，
而模型能看多长取决于账号（2026-12 实测）：

| 账号 | 模型能看到多少 | 我们怎么发 |
|---|---|---|
| 匿名、免费号 | 约 11 万 token，正文和附件共用 | 一律放正文；超过约 9 万 token 返回 400 `context_length_exceeded` |
| 付费号（只测过 Ultra） | 附件约 100 万 token | 正文超过「Prompt 字节上限」转成 `message.txt` 附件；超过约 90 万 token 返回 400 |

超了上游**不报错**：免费号从尾部静默截断——而最新消息拼在末尾，被吃掉的正是你刚问的那句，表现像"模型突然变笨"；
付费号单条正文超过约 77 万字节时整段被丢，只回一句问候。所以我们在发出之前判，超了就报 400，让客户端自己压缩上下文。
免费号转附件没用（附件跟正文共用额度，转了反而把最新内容放到最先被截掉的末尾），所以只有付费号转附件。
cookie 池里免费号和付费号混着放时，长对话挑到免费号会换付费号。token 用 o200k 分词器数，跟 Gemini 的数法差约 10%，上限留了余量。

## 配置

配置只有两个地方，按"改了要不要重启"分：

### 运行时配置 → 管理面板「设置」页

保存**立刻生效**，不用重启。存在数据库里，优先级高于 `config.json` 和命令行参数。

| 项 | 说明 |
|---|---|
| 默认模型 | 客户端没传 `model` 时用哪个 |
| 每 slot 并发 / RPM / RPH | 限流额度，0 = 不限 |
| Prompt 字节上限 | 只管付费号：正文超过它就转成文本附件发（模型能读到约 100 万 token），默认 128000。0 或超过 70 万都按 70 万算——付费号单条正文过了约 77 万字节会被上游整段丢掉。匿名和免费号不看这一项，一律按约 9 万 token 判（附件跟正文共用额度，转了没用）。超限都返回 400 `context_length_exceeded`，不静默截断 |
| 多轮（`multi_turn`） | 默认关。客户端每轮重发完整历史；匹配同一模型、工具配置和请求作用域内最长的已知历史前缀后，复用 Gemini 会话，只发送全部新增的用户消息或工具结果。支持普通聊天、function calling 和一批多条工具结果；图片输入和媒体模型不走续接。状态只保存在进程内，空闲 90 分钟或重启后需重建。不会扩大模型上下文窗口，也不提供 Google 模型缓存命中统计。 |
| 自动删会话（`auto_delete_conversation`） | 默认关。开启后每次出完结果自动删掉 gemini.google.com 上留下的这条会话，免得登录账号里堆一堆。开着「服务端多轮续接」时，多轮会话要留着才能续接，改成等它不再续接（空闲 90 分钟过期、续接失败、会话太多被淘汰）再删；服务重启前留下的多轮会话删不到。只登录态生效，异步 best-effort、删失败不影响响应。 |
| 临时对话（`temporary_chat`） | 默认关。开启后走 Gemini 网页端原生「临时对话」：会话压根不进账号的会话列表、不用于模型训练，比「自动删会话」更干净，还省掉那次删除请求。只登录态有意义；开了「服务端多轮续接」时自动不生效（临时对话不留列表，多轮要靠服务端留会话）。视频和音乐例外：临时对话的会话查不到历史，而它们的产物只能从历史里取，所以这两种照常建会话，取回产物后自动删掉。 |
| 生图下载原图/放大（`image_upscale`） | 默认关。开启后照网页「下载」按钮取生成的图：Ultra 号放大到宽高各 2 倍，普通号拿到未重新压缩的原始文件。每张图多一次请求；取不到就退回默认那张。见上文「生图 / 音乐」。 |
| 生图出错时改用（`image_fallback_models`） | 默认空（不换）。`gemini-image` 回出错话术、重试也失败时，按顺序改用这些文本模型出图，逗号分隔，如 `gemini-4-carbon,gemini-4-neon`。只在付费号上、用同一个号换；拒答和动图不换。见上文「生图 / 音乐」。 |
| 匿名优先（`anon_first`） | 默认关。开启后不需要登录态能力的请求（纯文本、非思考、无工具、不带图）走匿名、不占用 cookie 账号，省账号额度；用到 4 Hydrogen / 4 Neon / 4 Carbon / 扩展思考 / 生图 / 传文件这些才挑号。关掉则只要池里有号就一律用号。 |
| 严格模型校验（`strict_model`） | 默认关。账号某一档额度用完时，上游不报错，而是静默换成更弱的模型照样回 200。开启后，服务端自报的模型跟请求的不一致就不把降级回答当成功：换下一个号重试，全池都被降级就回 `429 insufficient_quota`（`code: model_downgraded`，带 `Retry-After`）。流式在吐出第一个字之前就判断，不会先吐一半再报错。媒体模型（生图/音乐/视频/画布）不参与判断。 |
| 降级冷却（`strict_model_cooldown_min`） | 配合严格模型校验：被降级的号在这个模型上歇多久再用，默认 300 分钟（网页端用量按 5 小时窗口算）。降级时会顺带查一次账号用量，5 小时或每周额度确实用完的，改成冷却到额度重置时间。0 = 不记，每次请求都重新试。 |
| 重试次数 / 重试间隔 / 上游超时 | |
| 超时后重试（`retry_on_timeout`） | 默认开。关掉后上游等满「上游超时」还没回完就直接报错，不再按重试次数重发：重发多半还是超时，一个请求最坏要等「超时 × 重试次数」，超长输入或慢模型（如 Carbon）下能拖十几分钟。空响应、出错话术等其他失败照常重试。 |
| 流式保活（`stream_keepalive_sec`） | 默认 0（关）。流式请求连续这么多秒没往客户端写东西，就发一次保活，防止前面的 nginx / Cloudflare / newapi 等中间层因连接空闲回 504。建议 15。OpenAI 两个接口发 SSE 注释行 `: ping`（客户端按规范忽略），`/v1beta` 发一块空正文（Google SDK 不认注释行）。**代价**：保活要先开流（HTTP 200），之后再失败只能在流里报错，拿不到 502/429 状态码，依赖状态码换渠道的客户端会受影响；秒级就失败的请求不受影响。非流式请求无效，只能调大中间层的超时。 |
| 明细保留天数 | 过期只删明细，聚合数据永久保留 |
| TLS 指纹 | `chrome_146`（默认）/ `chrome_144` / `chrome_133` / `firefox_147` / `safari_16_0` / `safari_ios_17_0` |
| Firefox 指纹（`firefox_fingerprint`） | 实验，默认关。开启后请求伪装成 Firefox：直连时 TLS 握手走 Firefox 指纹、UA 换成 Firefox、去掉 Chrome 专有的 `Sec-CH-UA`。cookie 从 Firefox 导出时建议配套打开。走代理时 TLS 这层改不了（见[指纹模拟](#指纹模拟)），只有 header 变 |
| Gemini `bl` 版本 | 上游前端版本号，过期时改这里 |
| 自动跟随 bl 版本（`gemini_bl_auto`） | 每 6 小时从 `/app` 页面抓一次最新版本号，抓不到或格式不对就用上面钉的值 |
| 熔断冷却（`proxy_cooldown_min`） | 代理连续失败 5 次后歇多久再自动放回池子，默认 120 分钟（实测被拦的出口 106-121 分钟自恢复）。0 = 不自动恢复，要去代理池页手动重置 |
| 无可用代理时退回直连（`fallback_direct`） | 默认关：代理全满或全熔断时直接报错，本机 IP 不暴露给上游。开：可用性优先，但上游会看到本机出口 |
| 账号严格绑定出口（`strict_proxy_binding`） | 默认关：账号绑定的代理满了或在熔断冷却时换别的出口并改绑。开：只换号、不换出口，号都出不去就返回 429，同一个号始终从同一个 IP 出去。代理被删除或手动禁用时仍会重新绑定 |
| cookie 失效时降级匿名（`fallback_anon`） | 默认关：直接报错，能立刻发现该换号了。开：继续跑，但要登录的模型会被静默降级成 3.5 Flash-Lite、思考链消失 |
| 新协议（`web_channel`） | 默认关。开启后对话改走网页新版用的 processSession（WebChannel）接口，而不是老的 StreamGenerate。后端是同一个，只换传输方式；老接口目前仍正常，老接口出问题时再打开。文本、看图、生图、匿名都已实测；多轮续接仍走老接口；扩展思考在新协议上暂时不生效（回报普通档）。 |
| 打印请求日志 | |

所有值都在后端做范围校验（比如 `retry_attempts` 只接受 1-10、超时 5-600 秒），
非法值会被拒绝并说明原因——浏览器端的限制随手就能绕过，真正的关卡在服务端。

### 凭证 → 也在面板

| 项 | 说明 |
|---|---|
| API Key | 首次启动自动生成，面板里可轮换或自定义 |
| Google Cookie | 面板「Cookie 池」页导入，保存即生效，可以导入多个账号。池里有账号后 `gemini-4-hydrogen` 等要登录的模型才会出现在模型列表里 |

两者都存在数据库里。已保存的值不回显（cookie 只显示识别到几个、关键项齐不齐）。

### 部署期配置 → `docker-compose.yml`

设置环境变量 `LOG_JSON=1` 可把 stderr 日志输出为逐行 JSON（`{"ts","level","msg"}`），方便接入日志采集；默认仍是 `[HH:MM:SS] ...` 文本。

只剩改了必须重启进程的：

| 项 | 位置 |
|---|---|
| 监听端口 | `ports` + `command: --port` |
| 数据库路径 | `volumes` + `command: --db` |
| `ADMIN_TOKEN` | `environment`，面板登录 token |

`API_KEY` 环境变量会锁死 API key（面板改不了），用于不希望运行时被改的部署。

`--proxy` 和 `--cookie-file` 是**播种参数**，不是第二套配置：启动时把值导入代理池 /
Cookie 池（按 URL、cookie 内容去重），之后一律从面板管理。改了重启即生效。

命令行参数仍然可用，定位是本地调试时的临时覆盖。优先级：
**面板改动 > CLI flag / `config.json` > 内置默认**。

不用 Docker 直接跑二进制时，可以把 `config.example.json` 复制成 `config.json` 当启动模板
（不传 `--config` 时会自动找当前目录的 `config.json`，其次
`$HOME/.config/gemini-web2api/config.json`）。里面的调优项面板改了就以面板为准，
`config.json` 只决定第一次启动的初值。

命令行参数全集：

| flag | 说明 |
|---|---|
| `--port` | 监听端口，默认 8083 |
| `--config` | 指定 `config.json` 路径 |
| `--db` | SQLite 路径，默认 `./data/gemini.db` |
| `--admin-token` | 面板登录 token，留空 = 面板不鉴权（只有绑 127.0.0.1 才可接受） |
| `--api-key` | 锁定 `/v1/*` 的 key（面板改不了），等价于 `API_KEY` 环境变量 |
| `--cookie-file` | 启动时把文件里的 cookie 导入 Cookie 池 |
| `--proxy` | 启动时把这个代理导入代理池 |
| `--impersonate` | TLS 指纹档位 |
| `--version` | 打印版本退出（Docker healthcheck 用的就是它） |

## Cookie（可选）

挂 Google 账号 cookie 后请求走登录态，多出来的能力是 **4 Hydrogen + 思考链**
（见上文「思考链」一节）、**读图 / 读视频**、**生图（`gemini-image`）/ 动图（`gemini-gif`）/ 音乐（`gemini-music`）
/ 画布（`gemini-canvas`）/ 生视频（`gemini-video`，要 Pro 号）**。免费账号实测
请求 Flash 路由回报的就是 `4 Hydrogen`。

深度研究（多步异步）仍**未实现**。

> 带 cookie 的请求必须额外携带一个 XSRF token，本项目会自动从 Gemini 页面取并按
> cookie 缓存、过期自动重取，无需配置。（这一步缺了会导致**所有**请求 400，
> 匿名反而不受影响——早期版本踩过这个坑。）

1. 浏览器登录 [gemini.google.com](https://gemini.google.com)
2. 推荐整串复制：DevTools (F12) → 网络 → 任一发往 `gemini.google.com` 的请求 → 右键「复制为 cURL」，
   取里面 `Cookie:` 那一整行。也可以 Application → Cookies → `https://gemini.google.com` 逐项抄
3. 至少要有：`SID` / `HSID` / `SSID` / `APISID` / `SAPISID` / `__Secure-1PSID` / `__Secure-1PSIDTS` / **`OSID`**
4. 粘进面板「Cookie 池 → + 导入 Cookie」。除了 `k=v; …` 整串，也认「复制为 cURL」整条命令（含 Windows 的 cmd 版）、
   Cookie-Editor / EditThisCookie 导出的 JSON 数组和 Playwright `storageState`，JSON 会按 domain 只留发往
   gemini.google.com 的项。或者写成 `cookie.txt` 后启动加
   `--cookie-file cookie.txt`（启动时导入池子，之后从面板管理）：
```
SID=...; HSID=...; SSID=...; APISID=...; SAPISID=...; __Secure-1PSID=...; __Secure-1PSIDTS=...; OSID=...
```

JSON 形式 `{"cookie": "SID=...; ...", "sapisid": "..."}` 也吃。带 `SAPISID` 的请求会自动
算 `SAPISIDHASH` 授权头，所以这一项不能少。

> **`OSID` 必须有**（2026-11 起）。它是 gemini.google.com 自己域名下的 cookie，缺了打开 Gemini
> 就被跳去 Google 登录页（`ServiceLogin?...&osid=1`），面板会标「缺 OSID」、检测会直接报缺 OSID。
> 在 google.com 的页面上导出、或者只抄了上面前七项，都会漏掉它，要在 **gemini.google.com 的页面上**导出。

**浏览器扩展自动同步**：仓库的 `extension/` 目录是一个浏览器扩展（Firefox / Chrome / Edge），每隔几分钟
把浏览器里当前的 gemini.google.com cookie 推到 `POST /admin/api/cookies/sync`，关键项一变化 30 秒内再推一次，
省掉手动重导。服务端按 `SAPISID + __Secure-1PSID` 加账号序号找到对应账号更新，找不到就新建；被自动停用的号同步到
新 cookie 后重新启用。浏览器关着时不同步。安装和设置见 [`extension/README.md`](extension/README.md)。
接口也可以自己调：body `{"cookie": "<整串或 JSON 数组>", "authuser": 0, "label": "可选"}`，带 `Authorization: Bearer <admin token>`。

**cookie 只有「Cookie 池」这一个入口**：每个请求按最久未用优先挑一个 enabled 账号，
挑中即推进轮转。池子里有 enabled 账号，`gemini-4-hydrogen` 等要登录的模型就会出现在模型列表里。

账号的「失败次数 / 最近成功」会随请求自动更新。判据是**只把确实是 cookie 的问题算作失败**：
401/403、页面没有登录态、被跳到 Google 登录页。网络错误、超时、代理失败、被 Google 拦（跳 `/sorry`）
一律不计——住宅代理的出口退化率很高，把这些算进去会让失败次数变成代理噪音，好 cookie 反而被记成
失败最多的那个。**连续 3 次鉴权失败的账号会被自动停用**（不删除，面板上标红，重导后再启用）。

注意「最近成功」只说明这个 cookie 参与的请求成功过，**不等于 cookie 仍然有效**：cookie
过期后 Gemini 不报错，只是把你当匿名用户。要确认有效性点列表里的「检测」按钮，它区分
"登录态有效"和"过期/无效"，不用发一次真实对话去试。

号多的时候用标题栏的「一键检测」：每个号（含停用的）抓一次页面，几个号同时查，同一出口的并发仍受单 IP
上限约束，不发对话、不耗额度。结果分三种：有效、失效、检测不了（断网、出口被拦，说明不了号的死活）。
「删除已失效」只删两种号：被自动停用的，和检测判为失效、之后没成功过的；删除前会列出来让你确认。
手动停用的号、检测不了的号不会被删。对应管理接口 `POST /admin/api/cookies/check-all`、
`GET` / `POST /admin/api/cookies/dead`。

**cookie 会自动续期，不用你操心**。两件事一起做：

- 上游几乎每个响应都会刷新 `SIDCC` / `__Secure-1PSIDCC` / `__Secure-3PSIDCC`，我们收下并写回账号。
- 每 10 分钟（启动后 15 秒先刷一次）往 `accounts.google.com/RotateCookies` 打保活：
  先用哨兵 payload 换发 `__Secure-1PSIDTS`（约 30 分钟过期的那张票，不刷就会被当匿名），
  再走浏览器 iframe 那条刷 SIDCC。同一账号 60 秒内不重复打，避免 429。

> **请用 Firefox 导出 cookie。** Chrome 新版本开了 Device Bound Session Credentials，
> 导出的会话绑在这台设备上，`*PSIDTS` 续不了，大概半小时到几小时就死。Firefox 没有
> 这层绑定，同一套保活可以一直续。用 Chrome 的话：开一个全新的隐私窗口登录、立刻导出、
> **马上关掉那个窗口**，不要让浏览器自己再去轮转同一份会话。

**每个账号会粘住自己的出口**。cookie 池和代理池如果各自独立轮转，同一个 Google 账号会
从几十个不同 IP 发出请求，这在 Google 眼里是账号共享的典型特征。账号首次用到哪个出口就
绑定下来，出口不可用了才换。默认「不可用」包括满了（并发 / RPM / RPH）和熔断冷却，这时会换出口并改绑；
打开 `strict_proxy_binding`（设置里「账号严格绑定出口」）后只换号不换出口，号都出不去就返回 429。
严格绑定下，用某个号时它的出口连不上，也会换下一个号，新号走它自己绑定的出口。
绑定也可以在 Cookie 池「编辑」里手动指定。

**浏览器里登了多个 Google 号？填「账号序号」。** 同一个浏览器里的多个号共用一份 cookie，
导出的那串 cookie 能当其中任何一个号用，具体是哪个号由请求地址决定（`/u/1/` 是第二个号）。
不填的话请求一律落在**默认号**（最先登录的那个）上——订阅如果在别的号上，付费模型会被静默
换成别的模型，而「检测」照样显示登录态有效。

- 在浏览器里切到你要用的那个号打开 Gemini，看地址栏：`gemini.google.com/u/1/app` 就填 `1`，
  没有 `/u/` 就是 `0`（默认）。导入或编辑 cookie 时填进「账号序号」
- 同一串 cookie 想当几个号用，就导入几次、各填各的序号
- 序号就是浏览器里的登录顺序，在浏览器里退出重登可能会变；变了改一下序号即可
- 也可以不用这个功能：在浏览器里退出所有号，先登订阅号，让它成为默认号再导出

**一个号挂了会自动换下一个**，不让整个请求陪葬——否则池子越大越容易踩雷。

## 代理池（白嫖路线核心）

**为什么需要**：单 IP 突发地打到一定次数就会被重定向到 `google.com/sorry/index`。
这个次数是 **80-180**，跨度很大，由**连接策略、出口质量和请求节奏**共同决定：

| 出口 | 连接策略 | 并发 | 节奏 | 被拦时的成功次数 |
|---|---|---|---|---|
| 住宅 | 复用连接池 | 10 | 无间隔 | 151 / 172 / 177 |
| 住宅 | 复用连接池 | 3 | 无间隔 | 103 / 111 |
| 住宅 | 每次新建连接 | 10 | 无间隔 | 106 / 109 |
| 住宅 | 每次新建连接 | 1 | 间隔 24s | 81 / 166 |
| 静态 | 复用连接池 | 10 | 无间隔 | 188 |
| 静态 | 复用连接池 | 1 | **10 次/分钟** | **800 次没被拦** |

判据只认 302 → `/sorry/`，出口都预筛过。

**连接复用值约 60%**：并发钉死 10、两臂同时起跑、全程只跑 80 秒（短到出口来不及
漂移），复用连接 172/177，每次新建 106/109。

**平缓节奏比什么都管用**：同一个静态 IP，突发打在 188 次被拦，改成 10 次/分钟连打
**800 次、跨 110 分钟一次没被拦**。所以默认 `per_ip_rph=80` 是很保守的下沿，
明确按低速率跑的部署可以调高很多。

> 早前这里写「放慢节奏没用」，判据是住宅出口上突发档 103-177 与慢速档 81-166 几乎
> 完全重叠。那个观察没错，但归因错了：住宅出口跑久了自己会退化（8 个预筛干净的
> 出口跑慢节奏，6 个中途失败率超 40%），退化盖过了节奏的影响。换静态 IP 排除掉
> 这个混淆项之后，节奏的作用非常明显。

**代理失败会提前消耗额度**：链路越脏上限来得越早，因为那些"失败"的请求有一部分其实
已经到达 Google 并被计数（慢速档实际发出 195 次才换到 166 次成功，真实消耗高 17%）。
别指望靠重试失败请求多榨产能。

**被拦之后是硬拦，约两小时自动恢复。** 两次独立复测各探测 30 次、间隔 20s、
跨约 10 分钟，合计 60 次零成功；继续探测到 **106-121 分钟**之间恢复正常。
代理池的熔断冷却默认取 120 分钟就是照这个来的。

对照：10 个 IP 各打 50 次（418 请求）零次 Google 拒绝。默认 `per_ip_rph=80` 落在突发
档实测区间的下沿。

**怎么解决**：在管理面板「代理池」页面加多个代理，**每个代理是一个独立的 IP slot**，享有独立的并发/RPM/RPH 配额。N 个代理 = N 倍总容量。

支持的代理协议：
- `http://user:pass@host:port`
- `https://user:pass@host:port`
- `socks5://user:pass@host:port`
- `socks5h://user:pass@host:port`（远程 DNS 解析，绕开本地 DNS 污染）

**自动调度规则**：
- 配了代理后，**不会再退回直连**（避免代理满了把主机 IP 也打爆；要可用性优先可打开 `fallback_direct`）
- 连续失败 5 次自动熔断（登录号取页面 token 时出口连不上、被跳到 /sorry 也算），冷却 `proxy_cooldown_min`（默认 120 分钟）后自动放回，管理面板也可手动重置
- 全部代理满 → 返回 HTTP 429（不消耗 Google 配额，等空位再重试）
- 全部代理被停用或在熔断冷却中 → 返回 HTTP 502 `proxy_unavailable`（这时不是限流，等冷却或检查代理）

**不读 `HTTPS_PROXY` / `ALL_PROXY` 环境变量。** 代理只从代理池里取
（`--proxy` / `config.json` 只是启动时往池子里播种）——否则宿主机上一个随手 export 的变量会悄悄改变
出口 IP，而面板显示的还是直连，排查时会误判。

## 指纹模拟

直连场景（无代理）走 [bogdanfinn/tls-client](https://github.com/bogdanfinn/tls-client)，TLS 握手 + HTTP/2 SETTINGS 帧 + ALPS 全部对齐真实 Chrome 146。Google 风控视角下，跟真浏览器无法区分。

走代理场景换用 stdlib `net/http` + `http.ProxyURL`（兼容性最佳），但应用层 header（`Sec-CH-UA` / `Sec-Fetch-*` / `User-Agent`）仍按 Chrome 146 真实值伪装。

**注意走代理时 TLS 指纹是我们自己的，不是出口节点的。** HTTP CONNECT 只建隧道，TLS
是我们跟 Google 端到端握的——JA3 回显实测：同一代理下 stdlib 和 tls-client 的 JA3
不同（代理没改写），而 stdlib 直连和过代理的 JA3 完全相同（代理层不介入 TLS）。所以
**配了代理，暴露给 Google 的就是 Go 标准库的指纹而不是 Chrome 146 的**。

但这不影响封禁阈值：同时起跑的对照里 tls-client Chrome_146 打到 111 次、Go stdlib
103 次，差 8 次，而同配置下出口之间的方差能到 36%（151 vs 111）。想让代理路径也走
Chrome 指纹得有别的理由（比如担心长期账号画像），不能指望换来产能。

**实测意外**：朴素 SDK 调用（如 Python urllib）触发风控时拿到 **HTTP 429**；伪装成 Chrome 后触发风控拿到 **HTTP 302** 跳转到 `google.com/sorry/index`（CAPTCHA 验证页）。两者本质都是 IP 黑名单，但 302 证明 Google 真的把我们认成了浏览器。

## 隐私

- **Prompt 和 response 内容永不入库**——只存元数据：模型、代理 ID、延迟、token 数、状态码、错误类型
- 历史 `prompt_preview` / `response_preview` 列从老版本迁移时自动 DROP
- Token 数用 [tiktoken-go](https://github.com/pkoukk/tiktoken-go) o200k_base BPE 分词器计算，不是 `len/4` 估算（Gemini 的分词器没公开，跟它差约 10%）。词表编在程序里，启动不联网下载，离线部署也能用
- Gemini 网页端不返回真 token 数（实测响应里没有任何 token/usage 字段，只能本地估算）
- **检查更新由浏览器发起，服务端不联网查版本**：打开面板时浏览器请求 `api.github.com` 的 latest release（结果缓存 6 小时），所以配了代理池的部署不会因为查更新从本机 IP 出网。不想要可以在「关于」页关掉自动检查

## OpenAI 协议覆盖

| 路径 | 状态 | 备注 |
|---|---|---|
| `POST /v1/chat/completions` | ✅ | 真流式：上游每出一帧就转发增量（实测 400 字中文回答产生 40 个 chunk）。chunk 序列为 `delta{role}` → `delta{content}`×N → 空 `delta`+`finish_reason` → `[DONE]`。带 `tools` 时正文照样逐段推，只把 tool_call 块扣住、收完整解析后再发 |
| `POST /v1/responses` | ✅ | OpenAI Responses API（Codex CLI 用）。真流式，事件序列逐段推；工具调用同上 |
| `POST /v1/messages` | ✅ | Anthropic Messages API（Claude Code / Anthropic SDK）。文本、图片、文档、tool_use/tool_result 和 SSE；无上游对应的采样参数收下忽略 |
| `POST /v1/messages/count_tokens` | ✅ | 本地 token 估算，返回 Anthropic 形状的 `input_tokens` |
| `POST /v1/images/generations`、`/v1/images/edits` | ✅ | OpenAI Images API，返回 data URL 或 `b64_json`；`n>1` 拒绝 |
| `/v1/files`、`/v1/files/{id}`、`/v1/files/{id}/content` | ✅ | 本地文件存储；`file_id` 可用于 `input_file` / `input_image` 附件 |
| `GET /v1/models` | ✅ | 匿名只列 2 个文本模型，池里有 cookie 时再列出要登录的那些 |
| `GET /` | ✅ | 健康检查，不鉴权，返回 status/version/models |
| `/v1beta/models/…`（Google 原生格式） | ✅ | 见 [Gemini 原生接口](#gemini-原生接口) |
| `/v1/audio/transcriptions`、`/v1/audio/translations` | ✅ | 复用音频附件上传和 Gemini 对话；支持 json/text/verbose_json/srt/vtt；另有 `/v1/audio/transcriptions/stream` WebSocket 分段转写 |
| `/v1/embeddings`、`/v1/images/*` | ❌ | 未实现，返回 404 |
| Function calling | ⚠️ | Prompt 级实现（让模型输出 ` ```tool_call``` ` 块，按 JSON 解析出完整调用），不是真协议层。**查私有数据/内部系统类可靠**，但 Gemini 自己能做的（如查天气）会被它直接回答，有副作用的动作（如发邮件）会被拒绝。**agentic 客户端（Codex 等）已可用**：4.11.0 前它们几十 KB 的系统提示会把工具指令冲没导致「已读乱回」，现已修复；4.12.0 起工具结果压成清爽成功/失败信号，弱模型不再因「命令无输出」误判失败而反复重试（实测同一任务从 26 轮循环降到 2-4 轮收尾）|
| `tool_choice` | ⚠️ | `none` 完全不注入工具定义；`required` 和指定函数会加强制措辞、并把其余工具从 prompt 裁掉。但 prompt 级实现**无法真正强制**——实测模型自己答得上来的问题（天气、2+2）即使 `required` 也照样直接作答 |
| `stream_options.include_usage` | ✅ | 在 `finish_reason` 之后补一个 `choices` 为空的 usage chunk |
| `usage` token 数 | ✅ | tiktoken o200k_base，与管理面板 requests 表同口径 |
| `n` > 1 | ❌ | 返回 400。上游只给一个候选，静默按 1 处理会让客户端少拿结果 |
| 采样参数 | ➖ | `temperature` / `top_p` / `max_tokens` / `stop` / `seed` / `presence_penalty` / `frequency_penalty` **收下即忽略，不报错**。Gemini 网页协议没有这些旋钮 |
| `response_format` / `logprobs` | ➖ | 未实现，收下即忽略 |
| Vision / 图片输入 | ⚠️ | **挂 cookie 时可用**：`image_url`（chat）和 `input_image`（responses）都认，支持 `data:` URL 和 http(s) 链接，单张 12MB 封顶。匿名态返回 400——匿名**能**把图传上去（`content-push.googleapis.com/upload/` 两步 resumable），但对话里引用被上游拒绝（`BardErrorInfo 1100`） |
| Audio | ✅ | `input_audio`（wav/mp3）和 `file` 音频附件可用，需要登录态；也支持 `/v1/audio/transcriptions` 与 WebSocket 分段转写。网页端有音乐生成（Lyria 3），需要登录态 |

## 项目结构

```
main.go                    只有一句 app.Run()；入口留在根目录，`go build .` 直接可用
internal/app/              全部实现
  app.go                   flag 解析 + 路由注册 + 启动
  config.go                配置加载 + 默认值
  client.go                tls-client (chrome146) + stdlib (走代理) 双 client
  gemini.go                模型表 + 80 槽 payload + 模型 header + StreamGenerate + wrb.fr 解析
  webchannel.go            新协议 processSession（WebChannel）传输，开关 web_channel
  conversation.go          服务端多轮续接（multi_turn）：匹配历史前缀，只发新增消息
  media.go                 生图 / 音乐 / 画布 / 视频：工具位 + 产物抽取与下载
  image_upscale.go         生图下载原图/放大（rpc c8o8Fe，开关 image_upscale）
  image_fallback.go        生图上游出错时改用文本模型出图（开关 image_fallback_models）
  search.go                联网搜索引用来源抽取
  strict_model.go          严格模型校验：识别静默降级、按（账号, 模型）冷却
  xsrf.go                  带 cookie 时必需的 XSRF token：抓取 + 按 cookie 缓存 + 过期自愈
  messages.go              OpenAI messages → prompt，tool_call 解析
  server.go                /v1/* + 限流入口 + 参数校验 + metrics 写入
  gemini_api.go            Gemini 原生接口 /v1beta/models/…（翻成同一条对话链）
  videos.go                /v1/videos 异步视频任务
  video_cooldown.go        视频额度用完的账号冷却 + 任务内换号
  video_quota.go           /admin/api/video-quota：按账号读历史统计视频用量
  quota.go                 /admin/api/quota：按账号查网页用量页的额度（jSf9Qc）
  mcp.go                   MCP server（/mcp）：web_search 等工具
  mcp_media.go             MCP 媒体工具：生图 / 音乐 / 视频
  sse.go                   SSE 写出器（懒发 header，失败仍能返回 502 JSON）
  ratelimit.go             每 IP slot 独立并发 / RPM / RPH 限流
  tokenizer.go             tiktoken o200k_base 单例
  apikey.go                API key（启动参数锁定 / 面板可轮换 双轨）
  db.go                    数据库 schema（SQLite / MySQL / PostgreSQL 共用）：sessions / requests / accounts / kv
  dbdialect.go             多数据库方言：SQL_DSN 选 MySQL / PostgreSQL，占位符改写
  proxy.go                 代理池 CRUD + 容量调度 + 熔断
  cookie_pool.go           Cookie 池数据层（CRUD + 最久未用优先挑选 + 健康度回写 + 刷新项合并）
  rotate.go                会话保活（RotateCookies：1PSIDTS 哨兵 + SIDCC iframe，间隔由服务端指定）
  upload.go                附件上传（content-push 两步 resumable）
  context_file.go          超长对话转文本附件
  vision.go                图片输入：data: URL / http(s) 链接 → 待上传附件
  bl.go                    上游前端版本号 bl 自动跟随
  scheduler.go             小时/天聚合 + 过期明细清理
  runtime.go               运行时配置快照（面板改完即时生效）
  admin.go                 /admin/api/* 鉴权 + REST
  admin_cookies.go         Cookie 池的 admin REST（返回前脱敏）
  admin_ui.go              embed admin_ui/
  admin_ui/                管理面板前端（单页 + Chart.js，随二进制打包，不走 CDN）
  gemini_test.go           协议层单测：payload 槽位、wrb.fr 解析、模型门控、限流
Dockerfile                 多阶段构建（alpine builder → distroless runtime）
docker-compose.yml         单容器，默认拉 ghcr 镜像，sqlite 挂 volume
.github/workflows/         docker.yml 推镜像 / release.yml 打 tag 发二进制
```

## 限制

- **单 IP 上限**：突发地打，实测 **80-180 次请求**后被重定向到 sorry 页（连接复用能多打约 60%：并发 10 时复用 172/177、每次新建 106/109）。但**平缓打几乎打不满**——静态 IP 上 10 次/分钟连打 800 次没被拦。默认 `per_ip_rph=80` 取的是区间下沿 → 要放大产能配代理池，或按低速率跑并调高限额
- **登录态功能**：生图（`gemini-image`）、动图（`gemini-gif`）、音乐（`gemini-music`）、画布（`gemini-canvas`）、生视频（`gemini-video`，只有 Pro 号——免费号被内容政策拒）已实现；深度研究没实现（多步异步流程）
- **Function calling**：prompt 级实现，模型不一定每次都按格式返回（OpenAI 真协议层我们做不到）
- **多模态**：读图/读视频要挂 cookie；生图/音乐/画布/生视频挂 cookie 可用，其中生视频还要 Pro/付费号
- **长上下文看账号**：匿名和免费号模型只看约 11 万 token（正文和附件共用，转附件不扩容），超过约 9 万 token 我们直接报 400；付费号转附件能读到约 100 万 token（只测过 Ultra）。免费号上真正的长对话仍需客户端自己压缩
- **token 数**：用 tiktoken o200k_base 估算（Gemini 真 tokenizer 未公开），跟 Gemma 分词器对照偏差在 ±12% 以内（中文数多、代码数少）
- **Cookie 有效性靠鉴权失败判断**：连续 3 次鉴权失败才自动停用（网络错误和 `/sorry` 拦截不算）。`last_ok_at` 只说明"这个 cookie 参与的请求成功过"，不等于它仍然有效——cookie 过期后 Gemini 不报错，只是把你当匿名用户，纯文本请求照样 200
- **Chrome 导出的 cookie 可能续不了**：新版 Chrome 的 Device Bound Session Credentials 把会话绑在设备上，`__Secure-1PSIDTS` 换发会 401。用 Firefox 导出即可长期续命

## 故障排查

| 现象 | 多半是什么 | 怎么办 |
|---|---|---|
| 我们返回 **429** | 所有 IP slot 的并发/RPM/RPH 都占满了，**不是 Google 拒绝**，没消耗上游配额 | 加代理，或在「设置」页调高限额 |
| 面板诊断显示 **302 → `google.com/sorry/index`** | 这个出口 IP 被 Google 拦了（80-180 次请求后，取决于连接策略和出口质量） | 换出口/加代理。**是硬拦不是概率性**（被拦后 60 次探测零成功），原地重试没有意义 |
| 偶发空响应、面板记为上游拒绝 | 上游瞬时拒绝（`1155`），没有可预测阈值，跟频率/并发/累积次数都无关 | 重发一次通常就好。**降 RPM 解决不了**，实测跟频率无关 |
| 请求全部超时 | 本机到 `gemini.google.com` 不通 | 配代理（面板「代理池」或 `--proxy`）。注意**不读 `HTTPS_PROXY` 环境变量** |
| 开着代理软件的 TUN 模式，浏览器能开 Gemini，本服务却超时或连不上 | Go 默认用自己的 DNS 解析，绕开了代理软件接管的系统解析（#96） | 启动前设环境变量 `GODEBUG=netdns=cgo`，改走系统解析器；或者直接在面板配代理 |
| 启动即退出，报 `unable to open database file (14)` | 容器以 nonroot(uid 65532) 运行，而 bind mount 的宿主目录属主是 root，写不进去 | 改用具名卷（compose 默认已是），或 `sudo chown -R 65532:65532 ./data` |
| 选 `gemini-4-hydrogen` 等直接报错 | 没配 cookie 时要登录的模型不暴露，这是故意的 | 在面板「Cookie 池」导入 cookie 后即可用 |
| 挂了 cookie 后请求全部 502 | cookie 已失效，取不到 XSRF token | 重新导出 cookie。判据：请求 `gemini-4-hydrogen` 若回报 3.5 Flash-Lite 就是失效了 |
| 「检测」报 **302 → `accounts.google.com/ServiceLogin`**，所有号同时出现 | 多半缺 `OSID`（2026-11 起必需），面板会标「缺 OSID」 | 在已登录的 gemini.google.com 页面重新导出完整 cookie（「复制为 cURL」取 `Cookie:` 行） |
| cookie 大约半小时就失效，保活没用 | Chrome 设备绑定会话，`__Secure-1PSIDTS` 换发 401 | 用 **Firefox** 重新登录再导出；点面板「保活」应能看到刷新了 `__Secure-1PSIDTS` |
| 付费号的 cookie，付费模型却回报 4 Hydrogen 或 3.5 Flash-Lite，「检测」显示登录态有效 | 浏览器里登了多个 Google 号，订阅不在默认号上，请求落到了默认号 | 在 Cookie 池给这条填「账号序号」（那个号的 Gemini 地址栏 `/u/1/` 就填 1），见上文 |
| 面板打不开 / 401 | `--admin-token`（或 `ADMIN_TOKEN`）没对上 | token 留空则不鉴权，只有绑 127.0.0.1 时才可接受 |

Docker 用默认 bridge 网络时上游可能返回空内容（Google 拒绝某些 NAT 段）。本项目**没有复现过**，真遇到可以试 `network_mode: host` 验证是不是这个原因。

## 常见问题（FAQ）

### 这和 Google 官方 Gemini API 有什么区别？需要 API Key 吗？

不需要。本项目不封装 `generativelanguage.googleapis.com`，而是直接反代 gemini.google.com 网页端的协议，
所以没有 API Key、没有付费配额这回事。代价是能力边界跟着网页端走：网页端有的（联网搜索、生图、音乐、画布、生视频）
这里能用，网页端没有的（深度研究）这里也没有。匿名（不挂 cookie）就能跑文本模型。

### 和 Sophomoresty/gemini-web2api（Python）、其它叫 gemini-web2api 的 Go 项目是什么关系？

本仓是独立的 Go 实现，早期摸网页协议时参考过 Python 版的思路（见文末友情链接），**不是移植版**；
其它同名的 Go 项目与本仓无关。本仓自己的特点：单二进制、utls 模拟 Chrome 真 TLS 指纹、代理池 + Cookie 池（自动续期、
账号粘住出口）、带管理面板、SQLite / MySQL / PostgreSQL、`/v1/videos` 异步视频接口、MCP 工具（搜索 / 生图 / 音乐 / 视频）。

### Cookie 为什么大约半小时就失效？怎么长期用？

失效的那张票是 `__Secure-1PSIDTS`（约 30 分钟过期）。本项目会定时用哨兵 payload 换发它并做保活，
**用 Firefox 登录导出的 cookie 可以一直续**。Chrome 新版本启用了设备绑定会话（DBSC），导出的 cookie 换发时会 401，
所以从 Chrome 导出的号半小时到几小时就死——换 Firefox 导出即可，不需要浏览器插件或挂机机器。

### 会被封号吗？封禁是按账号还是按 IP？

按**出口 IP + TLS 指纹**，不按账号。实测同一出口突发打 80～180 次会被重定向到 sorry 页，约两小时后自动恢复；
平缓地打（例如每分钟 10 次）连打 800 次没被拦。付费（Google AI Pro）**不会**提高这个阈值。
要放大产能靠代理池把请求分散到多个出口，而不是换账号。

### 免费账号和 Pro / 付费账号差在哪？

匿名（不挂 cookie）：`gemini-3.6-flash`、`gemini-3.5-flash-lite`，含联网搜索。前者走网页的 Auto，按问题分到 4 Hydrogen 或 3.5 Flash-Lite；后者固定 3.5 Flash-Lite。
挂免费账号 cookie：额外解锁 4 Hydrogen（`gemini-4-hydrogen`，`gemini-3.6-flash` / `gemini-3.8-flash` 也会落到它）、思考版（`-thinking`，免费号没有 High 档）、读图 / 读视频、生图、音乐、画布。
付费账号额外解锁：4 Neon（`gemini-4-neon` / `gemini-3.1-pro`）、4 Carbon（`gemini-4-carbon` / `gemini-4-argon`）、Hydrogen 的 High 思考档和生视频（`gemini-video` / `/v1/videos`）。

### 为什么每发一条消息，gemini.google.com 里就多出一个会话？

默认每个请求是独立会话。在面板「设置」勾选**服务端多轮续接**（`multi_turn`）后，匹配历史的请求会复用同一个网页会话和账号，只向 Gemini 发送新增消息，历史留在服务端。普通 function calling 和一次多条工具结果也能续接；图片输入、生图等媒体模型仍走独立请求。

客户端仍需每轮发送完整历史，包括 assistant 正文、工具调用及对应结果；保持系统提示、模型、工具定义和 `tool_choice` 稳定。历史被压缩或改写、配置变化、首次请求或服务重启时会新建会话。状态只在当前进程内保存，空闲 90 分钟过期；同一会话应顺序请求，并发分支会新建独立会话。

`/v1/responses` 和 `/v1/chat/completions` 可给每条独立会话设置不同的 `prompt_cache_key`，同一条会话后续保持不变；`user` 也参与会话作用域区分。`prompt_cache_key` 在这里仅用于**本地会话隔离**，不会向 Google 创建提示词缓存。共用 API key 的客户端应自行提供不同的会话标识，否则相同历史可能匹配同一个本地会话。Responses 只传 `previous_response_id` 不能替代完整历史。API 的 token 用量仍是本地对完整历史的估算，不是 Google 返回的真实用量或 `cached_tokens`。

开启「打印请求日志」后，`[conv] 续接命中` 表示匹配了本地会话；结合请求是否成功判断续接结果。它不能证明 Google 模型内部的缓存命中。多轮要靠网页上留着的会话续接，「临时对话」在多轮开启时不会生效；不想让多轮会话一直留在账号里，可以同时打开「自动删网页会话」，会话不再续接（空闲 90 分钟过期、续接失败等）后自动删掉。若选择每次独立请求，可用「临时对话」或「自动删网页会话」减少网页列表中的会话。

### 能当 Cursor / Dify / WorkBuddy 这类 agent 工具的后端吗？

能接（OpenAI 兼容），纯聊天和写代码没问题；但匿名和免费号模型只看约 11 万 token（超过约 9 万我们直接报 400），
agent 工具一次塞几万字系统提示和历史，几轮就到——这是网页端模型的先天限制，不是接入方式的问题；付费号能到约 100 万 token。
Function calling 是 prompt 级实现，模型不一定每次都按格式返回。

### 有 gemini-3.8-flash 吗？

名字还在（`gemini-3.8-flash` 与 `gemini-3.8-flash-thinking`，`gemini-3.7-flash` 作为别名保留），但上游已把这个模型原地升级成
4 Hydrogen，现在回报的都是 `4 Hydrogen`。新配置直接用 `gemini-4-hydrogen`。

### 能用 Gemini 4 Hydrogen 吗？怎么用？

模型名是 `gemini-4-hydrogen`，扩展思考用 `gemini-4-hydrogen-thinking`。在管理面板导入任意 Google 账号的 cookie 就行，免费号也能用
（免费号的思考版没有 High 档）；没配 cookie 时不暴露这两个模型。
开启 `strict_model` 后，其他模型的回答会按降级处理、换号重试，全池都不满足时返回 `429`。网页端的 High 档不等同于官方 API 的 `xhigh`，本项目不提供后者。

### 能用 Gemini 4 Carbon（原 4 Argon）吗？怎么用？

能，不需要 Gemini API key。模型名 `gemini-4-carbon`，老名字 `gemini-4-argon` 照样能用（同一条路由，上游 2026-11 把 4 Argon 改名成了 4 Carbon）。
条件只有一个：挂进来的 cookie 所属账号在 gemini.google.com 的模型选择器里能看到「4 Carbon」。看得到就是有权限
（Google AI Pro / Ultra 档，捆绑或学生优惠拿到的 Pro 一样算），把它的 cookie 配进管理面板、请求 `gemini-4-carbon` 即可。
免费号或没开权限的号发它，上游会**静默换成别的模型**（实测免费号现在拿到 4 Hydrogen）、不报错，所以本项目没配 cookie 时不暴露这个模型，也不走匿名。
配了 cookie 仍被降级，先去网页端确认该账号有没有「4 Carbon」；浏览器里登了多个号的，再确认 Cookie 池里这条的「账号序号」填对了。

思考版目前有个限制：请求 Carbon 时要带一个参数它才不会卡住（v4.29.0 起自动带），但这个参数会关掉思考档，
所以 `gemini-4-argon-thinking` 现在拿到的是普通档。找到两者兼得的办法之前先保证不卡。

### 3.1 Pro 呢？能用 Gemini 4 Neon 吗？

3.1 Pro 的位置现在是 **4 Neon**（网页上描述是「Deeper analysis」）。模型名 `gemini-4-neon`，思考版 `gemini-4-neon-thinking`
（目前拿到的是普通档：付费号上 Neon 不带那个防卡参数基本都会卡住，带了又没有 High 档，跟 Carbon 一样）；老名字 `gemini-3.1-pro` / `-thinking` 照样能用，是同一条路由。要付费 / Ultra 号的 cookie，
条件跟 Carbon 一样：账号在 gemini.google.com 的模型选择器里能看到「4 Neon」。

v4.29.0 曾把 `gemini-3.1-pro` 当成下线、直接返回 400，那时候付费号请求它被换成 3.5 Flash-Lite、清单里也还没有 Neon；
v4.31.0 起恢复。

注意 Neon 不是 Argon 的继任者：Argon 改名成了 Carbon（`gemini-4-argon` 落到 4 Carbon），Neon 是另一个模型。

### 生图用的是哪个模型？能出 2K 吗？

`gemini-image` 走的是网页端的生图工具位，不锁模型：网页端当前用什么生图后端（如 Nano Banana 2），这里就自动跟着。
默认拿到的图约 100 万像素（如 1376×768）。Ultra 号在「设置」打开**生图下载原图/放大**（`image_upscale`）后，
能拿到宽高各 2 倍的 2752×1536（约 2K）；普通号拿不到放大，但能拿到没被重新压缩的原始文件。

### 为什么在 Dify / 反向代理后面流式变成了一次性输出？

本项目是真流式（上游每出一帧就转发），带 `tools` 的请求和 `/v1/responses` 也是，只有工具调用块会收完整再发。
响应已带 `X-Accel-Buffering: no`，如果经过 Nginx 等反代仍被缓冲，检查反代自己的缓冲设置；本项目直连时是逐段输出的。

### 支持 MySQL / PostgreSQL 吗？

支持。设环境变量 `SQL_DSN`（`mysql://user:pass@host:3306/db` 或 `postgres://user:pass@host:5432/db?sslmode=disable`），
不设默认 SQLite；建表自动完成，三种库共用一套 schema。单机用 SQLite 最省事，多实例共享一个池子才需要 MySQL / PG。

## Star History

读到这儿，说明它对你有用。点个 ⭐ 让更多人找到它；遇到问题开 issue，改好的功能提 PR。

[![Star History Chart](https://api.star-history.com/svg?repos=zexadev/gemini-web2api-go&type=Date)](https://star-history.com/#zexadev/gemini-web2api-go&Date)

## 致谢

- [bogdanfinn/tls-client](https://github.com/bogdanfinn/tls-client) — Chrome 真指纹 TLS 库
- [pkoukk/tiktoken-go](https://github.com/pkoukk/tiktoken-go) — BPE tokenizer
- [modernc.org/sqlite](https://gitlab.com/cznic/sqlite) — 纯 Go SQLite（CGO-free，alpine 直接编）

## License

MIT — 详见 [LICENSE](LICENSE)

## 友情链接

- [Sophomoresty/gemini-web2api](https://github.com/Sophomoresty/gemini-web2api) —— 同类的 Python 实现，早期摸 Gemini 网页协议时借鉴过它的思路
- [LINUX DO](https://linux.do) —— 本项目在该社区分享

[![LinuxDo](https://img.shields.io/badge/%E7%A4%BE%E5%8C%BA-LinuxDo-blue?style=for-the-badge)](https://linux.do/)

