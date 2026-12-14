# GitHub Code Search MCP Server (Go)

基于 Go 与官方 [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk) 实现的 GitHub 只读代码检索与文件浏览 MCP 服务器，通过 Streamable HTTP 提供服务。

## 工具

| Tool | 说明 |
|------|------|
| `search_code` | 全 GitHub 代码搜索：关键词 + 仓库/语言/文件名/路径过滤，返回匹配源码片段；支持无结果时的仓库存在性校验与搜索服务健康探测 |
| `search_repo` | 按名称或关键词搜索仓库，返回 owner/name、描述、语言、星标数及归档标记 |
| `get_repo` | 获取仓库元信息（默认分支、可见性、星标数、归档状态、时间戳等），兼作仓库存在性检查并附带相似仓库建议 |
| `list_tree` | 浏览仓库目录树，支持子目录（`path`）、深度（`depth`）和条目数（`limit`）过滤 |
| `read_code` | 读取任意仓库文本文件，支持分支/标签/commit 及行号范围读取（上限 20 MiB） |
| `download` | 按原始字节下载任意仓库文件（含二进制和大文件）到本地目录（默认 `/tmp/github-mcp`） |
| `grep` | 在单文件内按 RE2 正则逐行搜索，返回匹配行号、整行内容及可选上下文行（`context_lines`），上限 10 MiB |

## 项目结构

```text
cmd/github-mcp/          CLI 入口、HTTP 服务与优雅退出
internal/config/         TOML 配置加载、默认值回退与路径规范化
internal/github/         GitHub REST/Raw 客户端、共享限流重试、TTL 缓存、归档诊断
internal/tools/          MCP Server 注册与 7 个工具处理器
```

## 构建与安装

需要 Go 1.24+（推荐最新稳定版）：

```bash
make install
mkdir -p ~/.config/github-mcp
cp config.example.toml ~/.config/github-mcp/config.toml
chmod 600 ~/.config/github-mcp/config.toml
# 编辑 config.toml，填入 GitHub 只读 token
```

启动必须通过 `--config` 指定配置文件（若配置中 `token` 为空，会自动回退读取环境变量 `GITHUB_TOKEN`）：

```bash
~/.local/bin/github-mcp --config ~/.config/github-mcp/config.toml
```

## systemd（用户级）

```bash
install -m 644 github-mcp.service ~/.config/systemd/user/github-mcp.service
systemctl --user daemon-reload
systemctl --user enable --now github-mcp
```

更新：

```bash
git pull
make install
systemctl --user restart github-mcp
```

## 配置

| 键 | 默认值 | 说明 |
|------|------|------|
| `token` | `""` | GitHub 只读 token（可由环境变量 `GITHUB_TOKEN` 补充）；`search_code` 必须认证 |
| `host` | `0.0.0.0` | 监听地址 |
| `port` | `8000` | 监听端口 |
| `max_retries` | `3` | 网络错误/503/限流重试次数 |
| `timeout` | `20` | API 请求超时秒数；raw 大文件自动放大（至少 60 秒） |
| `download_root` | `/tmp/github-mcp` | `download` 保存根目录 |

代理通过标准环境变量 `HTTPS_PROXY` / `HTTP_PROXY` / `NO_PROXY` 自动生效。

## 接入

- MCP 端点：`http://localhost:8000/mcp`
- 健康检查：`http://localhost:8000/healthz`

Claude Code：

```bash
# 全局生效，所有项目可用
claude mcp add --scope user --transport http github-mcp http://localhost:8000/mcp

# 仅当前项目生效
claude mcp add --transport http github-mcp http://localhost:8000/mcp
```

## 说明

- GitHub code search 仅索引仓库的**默认分支**，且**不索引归档仓库**；读取、浏览、grep 与下载类工具不受限制，并在检测到归档仓库时自动附带活跃替代仓库线索。
- `read_code`、`download`、`grep` 遇到超过 Contents API 内联上限（约 1 MiB）的文件时会自动回退至 `raw.githubusercontent.com`。
- `grep` 使用 Go 标准库 RE2 引擎（线性时间匹配，避免正则回溯风险），并附带 10 秒超时保护。
