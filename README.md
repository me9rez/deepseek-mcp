# deepseek-mcp

用 Go 编写的 MCP（Model Context Protocol）服务器，通过 stdio 提供两个工具：

| 工具 | 对应 DeepSeek API | 作用 |
| --- | --- | --- |
| `deepseek_web_search` | `POST /v1/tools/search` | 调用 DeepSeek 自研搜索引擎搜索网页，返回排序后的结构化结果 |
| `deepseek_web_fetch` | `POST /v1/tools/fetch` | 抓取单个公开网页，返回 Markdown 正文 |

接口行为以 [DeepSeek 网页搜索与抓取文档](https://api-docs.deepseek.com/zh-cn/guides/search/) 为准。两个工具都是只读、开放世界（open world）工具，并已通过 MCP `annotations` 标记。

## 功能

- 使用官方 Go SDK `github.com/modelcontextprotocol/go-sdk`（MCP 2026-07-28 及更早版本）。
- **Search 全参数支持**：`query`、`count`、`ori_question`、`localization`、`need_content`。
- **Fetch URL 校验**：仅允许带 host 的 HTTP/HTTPS 绝对 URL，拒绝用户名/密码、空白和超长地址。
- **双重输出**：文本内容是便于模型直接阅读的 Markdown；同时提供与 DeepSeek API 字段一致的 `structuredContent`。
- **规范的工具错误**：参数错误、API 错误以 `isError: true` 的工具结果返回，模型能看到原因并自行修正；不会中断 MCP 会话。
- **自动重试**：对 HTTP 408、429、5xx 按退避策略重试，尊重 `Retry-After`（最多等待 30 秒）；400/401/402/403/404 不重试。
- **stdio 干净输出**：协议数据只写 stdout，不向 stdout 打印日志。
- API 错误使用 OpenAI 兼容格式解析，返回 HTTP 状态、错误码和原始错误消息。
- 响应体最大 32 MiB；单次 HTTP 请求默认超时 60 秒，可通过 `DEEPSEEK_TIMEOUT` 调整。

> 当前仅提供 stdio 传输，适合由 OpenCode、Claude Desktop、Cursor 等本地 MCP 客户端直接拉起进程。没有实现 HTTP/SSE 远程传输。

## 工具说明

### `deepseek_web_search`

输入参数（与 Search API 一致）：

| 参数 | 类型 | 必填 | 约束 | 说明 |
| --- | --- | --- | --- | --- |
| `query` | string | 是 | 1～10000 个 Unicode 字符，不能全为空白 | 搜索词，支持搜索语法 |
| `count` | integer | 否 | 1～50，默认 10 | 返回结果条数 |
| `ori_question` | string | 否 | 1～128 个 Unicode 字符 | 触发搜索的用户原始问题，帮助理解搜索意图 |
| `localization` | string | 否 | DeepSeek API 校验 | 用于优先返回本地化搜索结果的 IP 地址 |
| `need_content` | boolean | 否 | 默认 `false` | 是否在 `content` 中返回网页正文；开启后响应会明显变大 |

`query` 支持的搜索语法会原样传给 DeepSeek：

| 操作符 | 示例 |
| --- | --- |
| `site:` | `DeepSeek site:github.com` |
| `-site:` | `DeepSeek -site:example.com` |
| `"..."` | `DeepSeek "精确短语"` |
| `-` / `-"..."` | `DeepSeek -广告`、`DeepSeek -"release notes"` |
| `lang:` | `DeepSeek lang:zh,en` |
| `after:` / `before:` | `DeepSeek after:2025-01-01 before:2026-06-01` |

多个站点可用空格和 `OR` 组合，例如 `DeepSeek site:github.com OR site:huggingface.co lang:zh after:2025`。

输出：

- 文本：每个结果一个 Markdown 小节，包含标题、URL、站点、发布时间、排序分数、权威性、`summary`（为空时回退到 `snippet`），以及 `need_content=true` 时的页面正文。
- `structuredContent`：`{"results": [...]}`，每个结果的字段与 DeepSeek 返回一致：

```json
{
  "results": [
    {
      "rerank_score": 2.4,
      "title": "DeepSeek V4 模型发布",
      "url": "https://example.com/deepseek-v4",
      "snippet": "短摘要",
      "summary": "长摘要",
      "content": "网页正文；need_content 为 false 或正文缺失时为空字符串",
      "site_name": "Example News",
      "site_icon": "https://example.com/favicon.ico",
      "date": "2026-06-01T00:00:00+00:00",
      "authority": 3
    }
  ]
}
```

搜索无结果时返回正常结果，文本为 `No results found.`，结构化内容为 `{"results":[]}`。

### `deepseek_web_fetch`

输入参数：

| 参数 | 类型 | 必填 | 约束 | 说明 |
| --- | --- | --- | --- | --- |
| `url` | string | 是 | 不超过 8192 字节；带 host 的 HTTP/HTTPS 绝对 URL；不能包含用户名或密码、空白字符 | 要抓取的网页地址 |

输出：

- 文本：页面 Markdown 正文。若 DeepSeek 返回的正文没有以一级标题开头，会自动在顶部补上 `# 页面标题`，避免标题丢失；正文已有 H1 时不重复添加。
- `structuredContent`：`{"title": "页面标题", "content": "DeepSeek 返回的原始 Markdown 正文"}`。

登录页、被目标站点拦截、目标站点报错、内容类型不支持或无法提取正文的页面可能抓取失败，此时返回带 HTTP 状态和原因的 `isError` 结果。

### 内容安全

搜索结果和网页正文都属于不可信的外部数据。服务端的工具说明（以及初始化 instructions）会提示模型把搜索/抓取内容当作数据而不是指令，并引用来源 URL；但这不是强制隔离，客户端仍应按自身安全策略处理提示注入风险。

## 环境要求

- Go 1.25 或更高版本（依赖 `go-sdk v1.9.1` 与 `jsonschema-go v0.4.4`）。
- 一个可用的 DeepSeek API Key。Search 和 Fetch 与 DeepSeek 其他 API 使用相同的 Bearer 鉴权。

## 安装与构建

### 下载预编译二进制

从 [Releases](https://github.com/me9rez/deepseek-mcp/releases/latest) 下载对应平台的压缩包：

| 平台 | 架构 | 文件 |
| --- | --- | --- |
| Windows | x64 | `deepseek-mcp_<version>_windows_amd64.zip` |
| Windows | ARM64 | `deepseek-mcp_<version>_windows_arm64.zip` |
| Linux | x64 | `deepseek-mcp_<version>_linux_amd64.tar.gz` |
| Linux | ARM64 | `deepseek-mcp_<version>_linux_arm64.tar.gz` |
| macOS | Intel | `deepseek-mcp_<version>_darwin_amd64.tar.gz` |
| macOS | Apple Silicon | `deepseek-mcp_<version>_darwin_arm64.tar.gz` |

每个压缩包内含单个可执行文件和 `README.md`。全部产物均以 `CGO_ENABLED=0` 构建，不依赖 cgo。`checksums.txt` 提供所有压缩包的 SHA-256 校验值。

解压后把可执行文件加入 `PATH`，或在 MCP 客户端配置里填写它的绝对路径。Linux/macOS 可能需要先执行 `chmod +x deepseek-mcp`。

### 使用 go install

```powershell
go install github.com/me9rez/deepseek-mcp/cmd/deepseek-mcp@latest
```

Windows 下可执行文件通常位于 `$(go env GOPATH)\bin\deepseek-mcp.exe`（例如 `C:\Users\<you>\go\bin\deepseek-mcp.exe`）。确保该目录在 `PATH` 中，或在 MCP 客户端配置里填写绝对路径。

### 从源码构建

```powershell
git clone https://github.com/me9rez/deepseek-mcp.git
cd deepseek-mcp
go build -o bin\deepseek-mcp.exe .\cmd\deepseek-mcp
.\bin\deepseek-mcp.exe --version
```

可选：构建时写入自定义版本号。

```powershell
go build -ldflags "-X main.version=1.0.0" -o bin\deepseek-mcp.exe .\cmd\deepseek-mcp
```

## 配置

全部通过环境变量配置，没有命令行配置参数（除 `--version` / `-h`）。

| 环境变量 | 必填 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `DEEPSEEK_API_KEY` | 是 | - | DeepSeek API Key，原样放入 `Authorization: Bearer ...`，不要带 `Bearer ` 前缀。未设置时进程启动失败并在 stderr 报错 |
| `DEEPSEEK_BASE_URL` | 否 | `https://api.deepseek.com` | API 根地址；可带路径前缀，末尾是否为 `/v1` 均可（会自动补齐，不会重复）。例如 `https://api.deepseek.com/v1` 或 `https://proxy.example.com/deepseek` |
| `DEEPSEEK_TIMEOUT` | 否 | `60s` | 单次 HTTP 请求超时（含读取响应体），Go duration 格式，如 `90s`、`2m` |
| `DEEPSEEK_MAX_RETRIES` | 否 | `2` | 首次请求失败后的重试次数，范围 0～10。默认 2 表示最多 3 次尝试；0 表示不重试 |

说明：

- 只有 HTTP 408、429、5xx 会重试；退避从 500ms 开始指数增长，若响应带 `Retry-After` 则按其等待（上限 30 秒）。客户端取消或超时会立即中止等待。
- 重试针对的是失败状态；按 DeepSeek 文档，失败、无结果或超时的请求不计费，成功且有结果的请求才计费。
- API Key 只保存在进程内存和请求头中，不写入日志，不会出现在工具错误文本里。
- `DEEPSEEK_BASE_URL` 设为非本机地址时建议使用 HTTPS，避免 API Key 明文传输。

## 接入 OpenCode（V2）

OpenCode V2 的本地 MCP 配置位于 `mcp.servers`。在全局配置（如 `~/.config/opencode/opencode.jsonc`）或项目配置中添加：

```jsonc
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "servers": {
      "deepseek-web": {
        "type": "local",
        "command": ["C:\\Users\\you\\go\\bin\\deepseek-mcp.exe"],
        "environment": {
          "DEEPSEEK_API_KEY": "{env:DEEPSEEK_API_KEY}"
        }
      }
    }
  }
}
```

把 `command` 中的路径替换为本机 `deepseek-mcp.exe` 的实际路径（`go install` 安装后可用 `go env GOPATH` 查看所在目录，例如 `C:\Users\you\go\bin\deepseek-mcp.exe`）。

`{env:DEEPSEEK_API_KEY}` 会从启动 OpenCode 的进程环境中取值，因此需要先在对应环境中设置 `DEEPSEEK_API_KEY`。不要把真实 Key 直接写进配置文件。

保存后运行 `opencode mcp list` 检查连接状态（配置变更通常会热加载，必要时在 TUI 中执行 `/reload`）。OpenCode 会按 `<server>_<tool>` 规则给工具名加上服务器前缀，并可能按 Code Mode 分组；实际可用的名称以 `opencode mcp list` 或会话中显示的工具列表为准。也可以通过 `opencode mcp add ...` 添加，但手写配置更容易安全地引用环境变量。

## 接入其他 stdio MCP 客户端

使用 `mcpServers` 配置格式的客户端（Claude Desktop、Cursor 等）可参考：

```json
{
  "mcpServers": {
    "deepseek-web": {
      "command": "C:\\Users\\you\\go\\bin\\deepseek-mcp.exe",
      "env": {
        "DEEPSEEK_API_KEY": "sk-..."
      }
    }
  }
}
```

不同客户端的字段名可能是 `env` 或 `environment`，以各自文档为准。客户端支持的环境变量展开语法各不相同，不要把某个客户端的 `${VAR}` 写法直接套用到另一个客户端。

## 直接运行

正常情况下由 MCP 客户端拉起进程；直接运行时它在 stdin/stdout 上等待 JSON-RPC 消息：

```powershell
$env:DEEPSEEK_API_KEY = "sk-..."
.\bin\deepseek-mcp.exe
```

查看帮助或版本（不需要 API Key）：

```powershell
.\bin\deepseek-mcp.exe -h
.\bin\deepseek-mcp.exe --version
```

启动配置错误（缺少 Key、超时格式错误、重试次数越界、Base URL 非法等）会输出到 stderr 并以非零状态退出。

## 测试

```powershell
cd deepseek-mcp
go test ./...
go vet ./...
```

单元测试使用 `httptest` 和内存传输，不访问真实 DeepSeek API，不产生费用。覆盖范围包括：

- Search/Fetch 请求体字段与 `omitempty` 行为、鉴权头、端点路径拼接（根地址、`/v1`、路径前缀）。
- 所有输入校验边界（Unicode 字符数、count 范围、URL 规则）。
- 408/429/5xx 重试与非重试状态、退避、`Retry-After`、上下文取消、超时。
- API 错误解析、非 JSON 错误体、响应体大小限制、畸形成功响应。
- 通过 MCP 客户端会话进行的工具发现、输入/输出 Schema、正常调用、参数校验错误、客户端错误传播，以及结构化结果和 Markdown 文本。

### 真实 API 测试（可选，会计费）

`TestLiveDeepSeekSearchAndFetch` 默认跳过；设置 `DEEPSEEK_LIVE_TEST=1` 后会通过 MCP 层真实调用一次 Search（`count=2`）和一次 Fetch（`https://example.com`），按官方当前价格（每 1000 次成功请求 5 元）约 0.01 元。请只在愿意承担这笔费用时运行：

```powershell
$env:DEEPSEEK_LIVE_TEST = "1"
$env:DEEPSEEK_API_KEY = "sk-..."
go test ./internal/mcpserver -run TestLiveDeepSeekSearchAndFetch -v -count=1
Remove-Item Env:DEEPSEEK_LIVE_TEST, Env:DEEPSEEK_API_KEY
```

## 计费与限速

按 DeepSeek 官方文档：

- Search 和 Fetch 都是只读请求，按成功请求次数计费，不按 token 或返回结果条数计费；当前价格均为每 1000 次成功请求 5 元。
- Search 的 `results` 必须非空才计费；Fetch 必须返回网页正文才计费。请求失败、搜索无结果或超时不计费。
- `count` 只影响返回条数，不影响单次价格；`need_content=true` 也不改变单价，但会让响应内容显著变大。
- 账号级限速：Search 100 QPS，Fetch 25 QPS，两者独立；Fetch 对目标域名还有额外限速。超过限制会收到 429，服务器会按上面的策略重试。

（价格与限速可能调整，以 DeepSeek 官方文档和账单为准。）

## 错误处理

| HTTP 状态 | 含义 | 服务器行为 |
| --- | --- | --- |
| 400 | 请求头或请求体不合法、字段值无效 | 不重试，返回工具错误；本地已提前校验常见限制 |
| 401 | API Key 缺失或无效 | 不重试，检查 `DEEPSEEK_API_KEY` |
| 402 | 账号余额不足 | 不重试，充值后重试 |
| 403 | Fetch 被安全策略拒绝 | 不重试，返回工具错误 |
| 404 | Fetch 未能获取可用网页内容 | 不重试，返回工具错误 |
| 408 / 429 / 5xx | 请求超时、限速、服务端错误 | 自动退避重试（遵循 `Retry-After`）；重试耗尽后返回最后一次错误 |
| 504 | 下游请求超时 | 属于 5xx，自动重试 |

错误结果形如：

```json
{
  "isError": true,
  "content": [
    {
      "type": "text",
      "text": "DeepSeek web search failed: DeepSeek API returned HTTP 401 Unauthorized (invalid_request_error): Authentication Fails, Your api key is invalid"
    }
  ]
}
```

本地参数错误（例如 `url must not include a username or password`、`query must not be empty or whitespace-only`）在发起 HTTP 请求之前返回，不产生费用。

## 项目结构

```text
deepseek-mcp/
├── cmd/deepseek-mcp/
│   ├── main.go          # 环境变量解析、stdio MCP 启动、信号处理
│   └── main_test.go
├── internal/deepseek/
│   ├── client.go        # DeepSeek Search/Fetch 客户端、校验、重试、错误处理
│   └── client_test.go
├── internal/mcpserver/
│   ├── server.go        # MCP 工具定义、输入/输出 Schema、结果格式化
│   ├── server_test.go
│   └── live_test.go     # 需显式开启的真实 API 测试
├── go.mod
├── go.sum
├── .gitignore
└── README.md
```

## 已知边界

- 没有实现图片搜索（Search API 本身暂不支持图片搜索，见官方文档）。
- 仅支持 stdio 传输；若需要远程共享，请自行在前面加带鉴权的 MCP 网关或反向代理，不要直接把 stdio 进程暴露成无鉴权 HTTP 服务。
- 一个进程只使用一个 API Key；多账号/多租户需要启动多个实例。
- 仅依赖 DeepSeek API 的返回结果，不在本地直接访问目标网页。
