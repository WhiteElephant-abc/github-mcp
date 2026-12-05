# GitHub Code Search MCP Server

单文件 MCP 服务器，通过 `uv run --script` 运行，提供 GitHub 代码搜索、读取、下载与 grep 工具。

## 工具

| Tool | 说明 |
|------|------|
| `search_code` | 全 GitHub 代码搜索：关键词 + 任意仓库/语言/文件名/路径过滤，返回文件路径和匹配源码片段 |
| `search_repo` | 按名称搜索仓库，返回 owner/name、描述、语言、star 数 |
| `get_repo` | 获取仓库元信息（默认分支、可见性、star 数等），兼作仓库存在性检查 |
| `list_tree` | 获取仓库文件树，支持按子目录、深度和条目数过滤 |
| `read_code` | 读取任意仓库任意文件：支持分支/标签/commit 指定、按行范围读取 |
| `download` | 下载任意仓库文件到本地下载目录（默认 `/tmp/github-mcp`），按原始字节保存 |
| `grep` | 在单个文件内按正则逐行搜索，返回匹配行号和整行内容 |

## 安装

依赖 [uv](https://docs.astral.sh/uv/)。`server.py` 内嵌 PEP 723 依赖声明，首次运行时 uv 自动安装。

```bash
install -m 755 server.py ~/.local/bin/github-mcp
mkdir -p ~/.config/github-mcp
cp config.example.toml ~/.config/github-mcp/config.toml
chmod 600 ~/.config/github-mcp/config.toml
# 编辑 config.toml，填入 token
```

启动必须用 `--config` 指定配置文件，没有默认路径。

## systemd（用户级）

```bash
install -m 644 github-mcp.service ~/.config/systemd/user/github-mcp.service
systemctl --user daemon-reload
systemctl --user enable --now github-mcp
```

服务文件中的启动命令：

```
%h/.local/bin/github-mcp --config %h/.config/github-mcp/config.toml
```

## 更新

```bash
git pull
install -m 755 server.py ~/.local/bin/github-mcp
systemctl --user restart github-mcp
```

## 配置

| 键 | 默认值 | 说明 |
|------|------|------|
| `token` | `""` | GitHub 只读 token；code search 必须认证 |
| `host` | `0.0.0.0` | 监听地址 |
| `port` | `8000` | 监听端口 |
| `max_retries` | `3` | 请求重试次数 |
| `timeout` | `20` | API 请求超时秒数；raw 大文件自动放大 |
| `download_root` | `/tmp/github-mcp` | `download` 保存根目录 |

代理通过环境变量 `HTTPS_PROXY` / `HTTP_PROXY` / `NO_PROXY` 设置，uv 安装依赖和服务器运行时都会读取。

## 接入

MCP 端点（端口由配置中的 `port` 决定）：

```
http://localhost:8000/mcp
```

Claude Code：

```bash
# 全局生效，所有项目可用
claude mcp add --scope user --transport http github-mcp http://localhost:8000/mcp

# 仅当前项目生效
claude mcp add --transport http github-mcp http://localhost:8000/mcp
```

## 说明

- GitHub code search 只索引仓库的**默认分支**，且**不索引归档仓库**；读取/下载类工具不受影响。
- `read_code`、`download`、`grep` 遇到超过 1 MiB 的文件时自动回退到 `raw.githubusercontent.com`。
- `read_code` 读取上限 20 MiB，`grep` 文件上限 10 MiB、正则匹配超时 10 秒。
- 下载文件位于下载目录（默认 `/tmp/github-mcp`），如果该目录在 tmpfs 上，重启后会丢失。
