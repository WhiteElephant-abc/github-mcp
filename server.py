#!/usr/bin/env -S uv run --script
# /// script
# requires-python = ">=3.12"
# dependencies = [
#   "mcp>=2.0.0",
#   "httpx>=0.27.0",
# ]
# ///
"""GitHub Code Search MCP Server — 提供 GitHub 代码搜索、读取、下载与 grep 工具"""

import argparse
import asyncio
import base64
import os
import re
import time
import tomllib
from pathlib import Path
from typing import Annotated
from urllib.parse import quote

import httpx
from mcp.server.mcpserver import MCPServer
from pydantic import Field

_DEFAULTS: dict = {
    "token": "",
    "host": "0.0.0.0",
    "port": 8000,
    "max_retries": 3,
    "timeout": 20,
    "download_root": "/tmp/github-mcp",
}


def _config_path() -> Path:
    """配置文件路径由 --config 参数指定。"""
    parser = argparse.ArgumentParser(description="GitHub MCP Server")
    parser.add_argument("--config", type=Path, required=True, help="TOML 配置文件路径")
    return parser.parse_args().config.expanduser()


def _load_config(path: Path) -> dict:
    """读取 TOML 配置；文件缺失或损坏时使用默认值。"""
    data = dict(_DEFAULTS)
    try:
        with path.open("rb") as f:
            data.update(tomllib.load(f))
    except FileNotFoundError:
        print(f"[github-mcp] 未找到配置文件 {path}，使用默认值", flush=True)
    except (OSError, tomllib.TOMLDecodeError) as e:
        print(f"[github-mcp] 读取配置失败 {path}: {e}，使用默认值", flush=True)
    try:
        data["port"] = max(1, min(int(data["port"]), 65535))
        data["max_retries"] = max(1, int(data["max_retries"]))
        data["timeout"] = max(1, int(data["timeout"]))
    except (TypeError, ValueError) as e:
        print(f"[github-mcp] 配置数值无效: {e}，使用默认值", flush=True)
        data = dict(_DEFAULTS)
    root = Path(str(data["download_root"])).expanduser()
    if not root.is_absolute():
        root = Path.home() / root
    data["download_root"] = str(root)
    return data


CONFIG = _load_config(_config_path())
TOKEN = str(CONFIG["token"])
API_BASE = "https://api.github.com"
RAW_BASE = "https://raw.githubusercontent.com"
MAX_LINES = 2000
MAX_RETRIES = int(CONFIG["max_retries"])
TIMEOUT = int(CONFIG["timeout"])
DOWNLOAD_ROOT = str(CONFIG["download_root"])
RATE_LIMIT_MAX_WAIT = 120.0  # 单次限流等待上限（秒）
READ_MAX_BYTES = 20 * 1024 * 1024
GREP_MAX_BYTES = 10 * 1024 * 1024
GREP_TIMEOUT = 10.0

_next_request_time = 0.0  # 全局共享的限流恢复时刻（epoch 秒）
_http_client: httpx.AsyncClient | None = None

mcp = MCPServer("GitHub Code Search")


class _ToolError(Exception):
    """携带可直接展示给调用方的错误信息"""


def _client() -> httpx.AsyncClient:
    """进程级共享客户端，复用连接池

    手动指定代理，避免解析 NO_PROXY 中的 IPv6 条目报错。"""
    global _http_client
    if _http_client is None or _http_client.is_closed:
        proxy_url = os.getenv("HTTPS_PROXY") or os.getenv("HTTP_PROXY")
        _http_client = httpx.AsyncClient(
            timeout=TIMEOUT,
            trust_env=False,
            proxy=proxy_url,
            follow_redirects=True,
            limits=httpx.Limits(max_keepalive_connections=20, keepalive_expiry=60.0),
        )
    return _http_client


def _transport_error(e: Exception) -> str:
    cause = f" cause={e.__cause__!r}" if e.__cause__ else ""
    return f"API 服务不可用 ({type(e).__name__}: {e!r}{cause})"


async def _wait_for_window() -> None:
    """等待共享限流窗口，单次等待不超过上限，避免长时间挂起。"""
    now = time.time()
    if _next_request_time <= now:
        return
    wait = min(_next_request_time - now, RATE_LIMIT_MAX_WAIT)
    print(f"[github-mcp] 共享限流窗口内，等待 {wait:.0f}s", flush=True)
    await asyncio.sleep(wait)


async def _get(
    client: httpx.AsyncClient,
    url: str,
    *,
    params: dict | None = None,
    headers: dict | None = None,
    timeout: float | None = None,
) -> httpx.Response:
    """GET 请求：传输错误/503 指数退避，限流按 Retry-After / Reset 等待（有上限、全局共享）"""
    global _next_request_time
    for attempt in range(MAX_RETRIES):
        await _wait_for_window()
        try:
            kwargs: dict = {"params": params, "headers": headers}
            if timeout is not None:
                kwargs["timeout"] = timeout
            resp = await client.get(url, **kwargs)
            if resp.status_code == 503 and attempt < MAX_RETRIES - 1:
                print(
                    f"[github-mcp] GitHub 服务端 503，退避 {2 ** attempt}s 后重试 url={url}",
                    flush=True,
                )
                await asyncio.sleep(2**attempt)
                continue
            if resp.status_code in (403, 429) and attempt < MAX_RETRIES - 1:
                wait = None
                retry_after = resp.headers.get("Retry-After")
                if retry_after:
                    try:
                        wait = max(1.0, float(retry_after))
                    except ValueError:
                        wait = None
                elif resp.headers.get("X-RateLimit-Remaining") == "0":
                    reset = resp.headers.get("X-RateLimit-Reset")
                    if reset:
                        try:
                            wait = max(1.0, float(reset) - time.time())
                        except ValueError:
                            wait = None
                if wait is not None:
                    wait = min(wait, RATE_LIMIT_MAX_WAIT)
                    _next_request_time = max(_next_request_time, time.time() + wait)
                    print(
                        f"[github-mcp] 限流 {resp.status_code} 等待 {wait:.0f}s 后重试"
                        f"（共享恢复时刻 {_next_request_time:.0f}） url={url}",
                        flush=True,
                    )
                    await asyncio.sleep(wait)
                    continue
            return resp
        except httpx.TransportError as e:
            print(
                f"[github-mcp] 传输错误 {type(e).__name__}，第 {attempt + 1}/{MAX_RETRIES} 次尝试失败，"
                f"退避 {2 ** attempt}s 后重试 url={url}",
                flush=True,
            )
            if attempt == MAX_RETRIES - 1:
                raise
            await asyncio.sleep(2**attempt)
    raise httpx.TransportError("unreachable")


def _headers(*, text_match: bool = False) -> dict[str, str]:
    headers: dict[str, str] = {
        "Accept": (
            "application/vnd.github.text-match+json"
            if text_match
            else "application/vnd.github+json"
        ),
        "X-GitHub-Api-Version": "2022-11-28",
        "User-Agent": "github-mcp",
    }
    if TOKEN:
        headers["Authorization"] = f"Bearer {TOKEN}"
    return headers


def _api_error(resp: httpx.Response) -> str:
    """根据 GitHub API 响应构建可读的错误信息"""
    if resp.status_code == 401:
        return "未提供或无效的 GITHUB_TOKEN，代码搜索必须认证"
    if resp.status_code == 403:
        remaining = resp.headers.get("X-RateLimit-Remaining")
        hint = f"（剩余额度 {remaining}）" if remaining else ""
        try:
            msg = resp.json().get("message", "")
        except ValueError:
            msg = ""
        if msg:
            return f"GitHub API 拒绝: {msg}{hint}"
        return f"GitHub API 限流或仓库访问被拒绝{hint}"
    if resp.status_code == 404:
        return "未找到：仓库或路径不存在（或 token 无访问权限）"
    try:
        msg = resp.json().get("message", resp.text)
    except ValueError:
        msg = resp.text
    return f"GitHub API 错误 {resp.status_code}: {msg}"


async def _search_healthy(client: httpx.AsyncClient) -> bool:
    """探测查询：GitHub 官方 docs 仓库搜 'GitHub'（必然命中），判断搜索服务是否正常"""
    try:
        resp = await _get(
            client,
            f"{API_BASE}/search/code",
            params={"q": "GitHub repo:github/docs", "per_page": 1},
            headers=_headers(),
        )
        # 故障时 total_count 可能 >0 但 items 为空，必须基于 items 判定
        return resp.status_code == 200 and bool(resp.json().get("items"))
    except Exception:
        return False


async def _repo_suggestions(client: httpx.AsyncClient, repo: str, limit: int = 3) -> str:
    """仓库不存在时，按名字末段搜索相似仓库，返回候选列表文本（失败返回空串）"""
    name = repo.split("/")[-1]
    try:
        resp = await _get(
            client,
            f"{API_BASE}/search/repositories",
            params={"q": name, "per_page": limit},
            headers=_headers(),
        )
        if resp.status_code != 200:
            return ""
        items = resp.json().get("items", [])
    except Exception as e:
        print(f"[github-mcp] 候选搜索失败 repo={repo} ({type(e).__name__}: {e!r})", flush=True)
        return ""
    if not items:
        return ""
    lines = ["\n相似仓库候选:"]
    for r in items[:limit]:
        lines.append(f"  - {r['full_name']} ⭐{r['stargazers_count']}（{r.get('language') or 'N/A'}）")
    return "\n".join(lines)


async def _fetch_file(
    client: httpx.AsyncClient,
    repo: str,
    path: str,
    ref: str | None,
    max_bytes: int | None = None,
) -> tuple[bytes, str, int]:
    """获取文件原始字节，返回 (data, sha, size)

    contents API 不返回内容（大文件）时回退 raw 端点；超过 max_bytes 直接拒绝；
    失败抛 _ToolError。"""
    url = f"{API_BASE}/repos/{repo}/contents/{quote(path, safe='/')}"
    params = {"ref": ref} if ref else None
    resp = await _get(client, url, params=params, headers=_headers())
    if resp.status_code == 404:
        info = await _get(client, f"{API_BASE}/repos/{repo}", headers=_headers())
        if info.status_code == 404:
            suggest = await _repo_suggestions(client, repo)
            raise _ToolError(f"仓库不存在（{repo}）{suggest}")
        if info.status_code != 200:
            raise _ToolError(_api_error(info))
        params = {"ref": ref or info.json()["default_branch"]}
        resp = await _get(client, url, params=params, headers=_headers())
    if resp.status_code != 200:
        raise _ToolError(_api_error(resp))

    body = resp.json()
    if isinstance(body, list):
        raise _ToolError(f"'{path}' 是目录而非文件")
    if not isinstance(body, dict):
        raise _ToolError("响应格式异常")
    size_hint = body.get("size")
    if max_bytes is not None and isinstance(size_hint, int) and size_hint > max_bytes:
        raise _ToolError(
            f"文件过大（{size_hint} B，上限 {max_bytes // (1024 * 1024)} MiB），"
            "请用 download 下载后查看"
        )
    if body.get("encoding") == "base64":
        data = base64.b64decode(body.get("content") or "")
        return data, body.get("sha", ""), body.get("size", len(data))

    # 大文件：contents API 返回 encoding=none，回退 raw 端点
    raw_ref = quote(ref, safe="/") if ref else "HEAD"
    raw = await _get(
        client,
        f"{RAW_BASE}/{repo}/{raw_ref}/{quote(path, safe='/')}",
        headers=_headers(),
        timeout=max(TIMEOUT * 3, 60),
    )
    if raw.status_code != 200:
        raise _ToolError(f"文件获取失败 (HTTP {raw.status_code})")
    return raw.content, body.get("sha", ""), len(raw.content)


async def _resolve_tree(
    client: httpx.AsyncClient, repo: str, ref: str | None, path: str
) -> str:
    """解析目录路径，返回其 tree SHA

    逐层请求非递归 tree，避免 contents API 最多 1000 条的限制。"""
    tree_ref = ref
    if not tree_ref:
        info = await _get(client, f"{API_BASE}/repos/{repo}", headers=_headers())
        if info.status_code == 404:
            suggest = await _repo_suggestions(client, repo)
            raise _ToolError(f"仓库不存在（{repo}）{suggest}")
        if info.status_code != 200:
            raise _ToolError(_api_error(info))
        tree_ref = info.json()["default_branch"]
    if not path:
        return tree_ref

    for part in path.split("/"):
        resp = await _get(
            client,
            f"{API_BASE}/repos/{repo}/git/trees/{tree_ref}",
            headers=_headers(),
        )
        if resp.status_code != 200:
            raise _ToolError(_api_error(resp))
        entries = resp.json().get("tree", [])
        entry = next((item for item in entries if item.get("path") == part), None)
        if entry is None:
            raise _ToolError(f"未找到路径 '{path}'（ref={ref or 'default'}）")
        if entry.get("type") != "tree":
            raise _ToolError(f"'{path}' 是文件而非目录；可用 read_code 读取")
        tree_ref = entry["sha"]
    return tree_ref


_repo_meta_cache: dict[str, tuple[float, dict]] = {}
_archive_notice_cache: dict[str, tuple[float, str]] = {}
_REPO_META_TTL = 600  # 秒


async def _repo_meta(client: httpx.AsyncClient, repo: str) -> dict | None:
    """获取仓库元信息（进程内缓存，避免归档检查重复请求）"""
    key = repo.lower()
    now = time.time()
    cached = _repo_meta_cache.get(key)
    if cached and now - cached[0] < _REPO_META_TTL:
        return cached[1]
    try:
        resp = await _get(client, f"{API_BASE}/repos/{repo}", headers=_headers())
        if resp.status_code != 200:
            return None
        data = resp.json()
    except Exception as e:
        print(f"[github-mcp] 仓库元信息获取失败 repo={repo} ({type(e).__name__}: {e!r})", flush=True)
        return None
    _repo_meta_cache[key] = (now, data)
    return data


async def _readme_text(client: httpx.AsyncClient, repo: str) -> str | None:
    """README 文本（最多 64 KiB）；没有 README 返回空串，请求失败返回 None。"""
    try:
        resp = await _get(client, f"{API_BASE}/repos/{repo}/readme", headers=_headers())
        if resp.status_code == 404:
            return ""
        if resp.status_code != 200:
            return None
        content = resp.json().get("content")
        if not content:
            return ""
        return base64.b64decode(content).decode("utf-8", errors="ignore")[:65536]
    except Exception:
        return None


async def _owner_repos(
    client: httpx.AsyncClient, owner: str, limit: int = 5
) -> list[str] | None:
    """owner（组织或用户）下最近更新的未归档仓库；请求失败返回 None。"""
    failed = False
    for qualifier in ("org", "user"):
        try:
            resp = await _get(
                client,
                f"{API_BASE}/search/repositories",
                params={
                    "q": f"{qualifier}:{owner} archived:false",
                    "sort": "updated",
                    "order": "desc",
                    "per_page": limit,
                },
                headers=_headers(),
            )
        except Exception as e:
            print(
                f"[github-mcp] owner 仓库搜索失败 owner={owner} ({type(e).__name__}: {e!r})",
                flush=True,
            )
            failed = True
            continue
        if resp.status_code != 200:
            failed = True
            continue
        try:
            names = [
                item.get("full_name", "")
                for item in resp.json().get("items", [])
                if item.get("full_name")
            ]
        except Exception:
            failed = True
            continue
        if names:
            return names
    return None if failed else []


async def _archived_notice(
    client: httpx.AsyncClient,
    repo: str,
    data: dict | None = None,
    include_description: bool = True,
) -> str:
    """仓库已归档时返回警告和四类事实，否则返回空串。"""
    meta = data or await _repo_meta(client, repo)
    if not meta or not meta.get("archived"):
        return ""

    key = f"{repo.lower()}|{include_description}"
    now = time.time()
    cached = _archive_notice_cache.get(key)
    if cached and now - cached[0] < _REPO_META_TTL:
        return cached[1]

    ok = True
    same_owner = await _owner_repos(client, repo.split("/")[0], limit=5)
    if same_owner is None:
        same_owner = []
        ok = False

    reserved = {"orgs", "users", "topics", "sponsors", "marketplace", "login", "settings"}
    site_matches: list[str] = []
    try:
        resp = await _get(
            client,
            f"{API_BASE}/search/repositories",
            params={"q": f"{repo.split('/')[-1]} archived:false", "per_page": 5},
            headers=_headers(),
        )
        if resp.status_code != 200:
            ok = False
        else:
            site_matches = [
                item.get("full_name", "")
                for item in resp.json().get("items", [])
                if item.get("full_name") and item.get("full_name", "").lower() != repo.lower()
            ]
    except Exception as e:
        print(
            f"[github-mcp] 全站候选搜索失败 repo={repo} ({type(e).__name__}: {e!r})",
            flush=True,
        )
        ok = False

    readme = await _readme_text(client, repo)
    if readme is None:
        readme = ""
        ok = False

    readme_matches: list[str] = []
    for match in re.finditer(
        r"(?<![A-Za-z0-9_.-])github\.com/([A-Za-z0-9_.-]+)(?:/([A-Za-z0-9_.-]+))?",
        readme,
    ):
        org = match.group(1).rstrip(".,);]")
        ref = (match.group(2) or "").rstrip(".,);]")
        if org.lower() in reserved:
            continue
        found = f"{org}/{ref}" if ref else org
        if found.lower() != repo.lower() and found not in readme_matches:
            readme_matches.append(found)
        if len(readme_matches) >= 5:
            break

    pushed = (meta.get("pushed_at") or "未知")[:10]
    lines = [f"\n⚠ {repo} 已归档，停止更新（最后推送 {pushed}）。"]
    desc = (meta.get("description") or "").strip()
    if desc and include_description:
        lines.append(f"描述: {desc[:300]}")
    if same_owner:
        lines.append("同 owner 的未归档仓库: " + "、".join(same_owner[:5]))
    if site_matches:
        lines.append("按名称搜索到的未归档仓库: " + "、".join(site_matches[:5]))
    if readme_matches:
        lines.append("README 中出现的 GitHub 链接: " + "、".join(readme_matches[:5]))
    text = "\n".join(lines)
    if ok:
        _archive_notice_cache[key] = (now, text)
    return text


@mcp.tool(structured_output=False)
async def search_code(
    query: Annotated[str, Field(description="搜索关键词，GitHub code search 语法，例如 'fun Any?.toString'。高级限定符也可直接内联传入（如 'foo in:file'）。引号用法：空格分隔=多词 AND（词序不限）；双引号=精确短语（词序固定，如 '\"const val size\"'）；连字符开头=排除该词（带连字符的词需加引号，如 '\"-gx\"'）；无法直接搜索引号字符本身（引号是语法定界符，代码内的引号被忽略）")],
    repo: Annotated[str | None, Field(description="限定仓库，格式 owner/name，例如 'JetBrains/kotlin'。不传则搜索全 GitHub 所有仓库")] = None,
    language: Annotated[str | None, Field(description="按语言过滤，例如 'kotlin'")] = None,
    filename: Annotated[str | None, Field(description="按文件名过滤（精确匹配，glob 通配符如 *.kt 不生效），例如 'String.kt'")] = None,
    path: Annotated[str | None, Field(description="按文件路径过滤，例如 'stdlib/common/src'")] = None,
    limit: Annotated[int, Field(description="返回结果数量，默认 10，最大 50")] = 10,
) -> str:
    """在 GitHub 上搜索任意仓库中的代码。

    默认只搜索仓库的默认分支。搜索结果包含仓库名、文件路径、URL 和匹配的源码片段。"""
    q = query
    if repo:
        q += f" repo:{repo}"
    if language:
        q += f" language:{language}"
    if filename:
        q += f" filename:{filename}"
    if path:
        q += f" path:{path}"
    per_page = max(1, min(int(limit), 50))
    client = _client()
    notice = await _archived_notice(client, repo) if repo else ""

    try:
        resp = await _get(
            client,
            f"{API_BASE}/search/code",
            params={"q": q, "per_page": per_page},
            headers=_headers(text_match=True),
        )
        if resp.status_code != 200:
            return f"搜索失败: {_api_error(resp)}"
        data = resp.json()
        items = data.get("items", [])
        total = data.get("total_count", 0)
        if not items:
            if repo:
                # 搜索 API 对不存在的 repo qualifier 静默返回 0 结果，用探针区分"仓库不存在"与"无匹配"
                info = await _get(client, f"{API_BASE}/repos/{repo}", headers=_headers())
                if info.status_code == 404:
                    suggest = await _repo_suggestions(client, repo)
                    return f"搜索失败: 仓库不存在（{repo}）{suggest}"
                if info.status_code != 200:
                    return f"搜索失败: {_api_error(info)}"
            if not await _search_healthy(client):
                return "GitHub 搜索服务异常，请稍后重试或检查 GitHub 状态页"
            return f"未找到与 '{q}' 相关的代码。" + notice
    except Exception as e:
        return f"搜索失败: {_transport_error(e)}"

    lines = [f"搜索 '{q}' 的结果，共 {total} 处匹配（显示前 {len(items)} 条）:\n"]
    for i, item in enumerate(items, 1):
        name = item["repository"]["full_name"]
        file_path = item["path"]
        lines.append(f"{i}. **{name}** — `{file_path}`")
        lines.append(f"   {item['html_url']}")
        for match in item.get("text_matches", []):
            fragment = match.get("fragment", "").strip()
            if fragment:
                for fl in fragment.splitlines()[:5]:
                    lines.append(f"   > {fl}")
        lines.append("")
    return "\n".join(lines) + notice


@mcp.tool(structured_output=False)
async def search_repo(
    query: Annotated[str, Field(description="仓库名关键词，例如 'kotlinx-io' 或 'ktor'")],
    limit: Annotated[int, Field(description="返回结果数量，默认 5，最大 50")] = 5,
) -> str:
    """按名称搜索 GitHub 仓库。

    返回仓库全名（owner/name）、描述、语言、star 数，用于定位正确的仓库
    （如组织名拼写不确定时纠错）。"""
    per_page = max(1, min(int(limit), 50))
    try:
        resp = await _get(
            _client(),
            f"{API_BASE}/search/repositories",
            params={"q": query, "per_page": per_page},
            headers=_headers(),
        )
    except Exception as e:
        return f"搜索失败: {_transport_error(e)}"

    if resp.status_code != 200:
        return f"搜索失败: {_api_error(resp)}"

    items = resp.json().get("items", [])
    if not items:
        return f"未找到仓库 '{query}'。"

    lines = [f"搜索仓库 '{query}' 的结果（{resp.json().get('total_count', 0)} 处匹配，显示前 {len(items)} 条）:\n"]
    for i, r in enumerate(items, 1):
        archived = "（已归档）" if r.get("archived") else ""
        lines.append(
            f"{i}. **{r['full_name']}** ⭐{r['stargazers_count']} "
            f"({r.get('language') or 'N/A'}){archived}"
        )
        lines.append(f"   {r['html_url']}")
        desc = (r.get("description") or "").strip()
        if desc:
            lines.append(f"   {desc[:120]}")
        lines.append("")
    if any(r.get("archived") for r in items):
        lines.append("⚠ 结果中包含已归档仓库（已停止更新）。")
    return "\n".join(lines)


@mcp.tool(structured_output=False)
async def get_repo(
    repo: Annotated[str, Field(description="仓库名，格式 owner/name，例如 'Kotlin/kotlinx-io'")],
) -> str:
    """获取 GitHub 仓库信息，同时检查仓库是否存在。

    返回仓库全名、可见性、默认分支、star 数、语言、描述等元信息。
    仓库不存在时给出明确提示。"""
    client = _client()
    try:
        resp = await _get(client, f"{API_BASE}/repos/{repo}", headers=_headers())
        if resp.status_code == 404:
            suggest = await _repo_suggestions(client, repo)
            return f"仓库不存在（{repo}）{suggest}"
    except Exception as e:
        return f"查询失败: {_transport_error(e)}"
    if resp.status_code != 200:
        return f"查询失败: {_api_error(resp)}"

    r = resp.json()
    lines = [
        f"# {r['full_name']}",
        f"可见性: {'private' if r.get('private') else 'public'}  | 默认分支: {r.get('default_branch')}  | "
        f"⭐{r.get('stargazers_count', 0)}  | 语言: {r.get('language') or 'N/A'}  | "
        f"归档: {'是' if r.get('archived') else '否'}",
        f"URL: {r['html_url']}",
    ]
    desc = (r.get("description") or "").strip()
    if desc:
        lines.append(f"描述: {desc[:150]}")
    if r.get("fork"):
        parent = (r.get("parent") or {}).get("full_name", "未知")
        lines.append(f"来源: fork 自 {parent}")
    lines.append(f"创建时间: {r.get('created_at')}")
    lines.append(f"推送时间: {r.get('pushed_at')}")
    lines.append(f"更新时间: {r.get('updated_at')}")
    if r.get("archived"):
        lines.append(await _archived_notice(client, repo, r, include_description=False))
    return "\n".join(lines)


@mcp.tool(structured_output=False)
async def list_tree(
    repo: Annotated[str, Field(description="仓库名，格式 owner/name，例如 'Kotlin/kotlinx-io'")],
    ref: Annotated[str | None, Field(description="分支、标签或 commit SHA。不传则使用仓库默认分支")] = None,
    path: Annotated[str | None, Field(description="限定子目录，例如 'core/common/src'。不传则返回整个仓库树")] = None,
    depth: Annotated[int | None, Field(description="目录深度限制：1=只列直接子项，2=子项+孙项。与 path 组合时从 path 之下计算")] = None,
    limit: Annotated[int, Field(description="最大返回条目数（防爆兜底），默认 200，最大 1000")] = 200,
) -> str:
    """获取仓库的目录结构（文件树）。

    可按子目录（path）和深度（depth）过滤，返回路径、类型（目录/文件）、大小。
    用于浏览仓库结构后定位文件路径。"""
    limit = max(1, min(int(limit), 1000))
    prefix = (path or "").strip("/")
    client = _client()
    notice = await _archived_notice(client, repo)

    try:
        tree_ref = await _resolve_tree(client, repo, ref, prefix)
        resp = await _get(
            client,
            f"{API_BASE}/repos/{repo}/git/trees/{tree_ref}",
            params={"recursive": "1"} if depth != 1 else None,
            headers=_headers(),
        )
        if resp.status_code == 404:
            return f"查询失败: 仓库或 ref 不存在（{repo}@{ref or 'default'}）"
        if resp.status_code != 200:
            return f"查询失败: {_api_error(resp)}"
        data = resp.json()
    except _ToolError as e:
        return f"查询失败: {e}"
    except Exception as e:
        return f"查询失败: {_transport_error(e)}"

    truncated = data.get("truncated", False)
    base = f"{prefix}/" if prefix else ""
    items = []
    for item in data.get("tree", []):
        p = item.get("path", "")
        if depth is not None and p and p.count("/") + 1 > depth:
            continue
        full = f"{base}{p}"
        if item.get("type") == "tree":
            items.append(f"{full}/")
        else:
            size = item.get("size")
            items.append(f"{full}" + (f" ({size} B)" if size is not None else ""))
    if not items:
        return f"未找到路径 '{prefix or '/'}'（ref={ref or 'default'}）"
    shown = items[:limit]
    lines = [
        f"# {repo} 文件树（ref={ref or 'default'}，共 {len(items)} 项，显示 {len(shown)} 条"
        + ("，结果不完整" if truncated else "")
        + "):\n"
    ]
    lines.extend(shown)
    if len(items) > limit:
        lines.append(f"\n... 还有 {len(items) - limit} 项，可用 path/depth 参数缩小范围")
    return "\n".join(lines) + notice


@mcp.tool(structured_output=False)
async def read_code(
    repo: Annotated[str, Field(description="仓库名，格式 owner/name，例如 'JetBrains/kotlin'")],
    path: Annotated[str, Field(description="文件路径，例如 'libraries/stdlib/src/kotlin/kotlin.kt'")],
    ref: Annotated[str | None, Field(description="分支、标签或 commit SHA。不传则使用仓库默认分支")] = None,
    start_line: Annotated[int, Field(description="起始行号（从 1 开始），只返回该行起的部分")] = 1,
    max_lines: Annotated[int, Field(description="返回行数，默认 500，最大 2000")] = 500,
) -> str:
    """读取 GitHub 任意仓库中指定文件的内容。

    根据仓库、文件路径和分支读取源码，支持只读取指定行范围（start_line / max_lines），
    便于定位任意一行代码。返回带行号的源码和文件元信息。"""
    start_line = max(1, int(start_line))
    max_lines = max(1, min(int(max_lines), MAX_LINES))
    client = _client()
    notice = await _archived_notice(client, repo)

    try:
        data, sha, size = await _fetch_file(client, repo, path, ref, max_bytes=READ_MAX_BYTES)
    except _ToolError as e:
        return f"读取失败: {e}"
    except Exception as e:
        return f"读取失败: {_transport_error(e)}"

    if len(data) > READ_MAX_BYTES:
        return (
            f"读取失败: 文件过大（{len(data)} B，上限 {READ_MAX_BYTES // (1024 * 1024)} MiB），"
            "请用 download 下载后查看"
        )
    text = data.decode("utf-8", errors="replace")
    all_lines = text.splitlines()
    total = len(all_lines)
    if start_line > total:
        return (
            f"# {repo} — {path}\n"
            f"ref={ref or 'default'}  | 共 {total} 行  | start_line={start_line} 超出文件范围"
        ) + notice
    end = min(start_line - 1 + max_lines, total)
    selected = all_lines[start_line - 1 : end]
    width = len(str(end))

    out = [
        f"# {repo} — {path}",
        f"ref={ref or 'default'}  | 共 {total} 行  | 显示 {start_line}-{end}  | sha={sha[:12]}  | size={size}",
    ]
    out.extend(f"{i:>{width}} | {line}" for i, line in enumerate(selected, start_line))
    return "\n".join(out) + notice


def _dest_path(repo: str, path: str) -> str:
    """拼出并校验下载路径，确保落在下载根目录内。"""
    parts = repo.split("/")
    if len(parts) != 2 or any(not part or part in (".", "..") for part in parts):
        raise ValueError(f"仓库名格式错误（{repo}），应为 owner/name")
    root = os.path.realpath(os.path.expanduser(DOWNLOAD_ROOT))
    if root == os.path.sep:
        raise ValueError("下载根目录不能是 /")
    dest = os.path.realpath(os.path.join(root, *parts, path.lstrip("/")))
    if dest == root or os.path.commonpath([root, dest]) != root:
        raise ValueError(f"非法文件路径（{path}），越出下载目录")
    return dest


@mcp.tool(structured_output=False)
async def download(
    repo: Annotated[str, Field(description="仓库名，格式 owner/name，例如 'JetBrains/kotlin'")],
    path: Annotated[str, Field(description="文件在仓库中的路径，例如 'libraries/stdlib/src/kotlin/Library.kt'")],
    ref: Annotated[str | None, Field(description="分支、标签或 commit SHA。不传则使用仓库默认分支")] = None,
) -> str:
    """下载 GitHub 仓库中的文件到本地磁盘。

    保存到本地下载目录下的 <owner>/<repo>/<仓库内路径>，默认根目录
    /tmp/github-mcp。按原始字节写入，支持二进制文件。"""
    try:
        dest = _dest_path(repo, path)
    except ValueError as e:
        return f"下载失败: {e}"

    client = _client()
    notice = await _archived_notice(client, repo)
    try:
        data, sha, _ = await _fetch_file(client, repo, path, ref)
    except _ToolError as e:
        return f"下载失败: {e}"
    except Exception as e:
        return f"下载失败: {_transport_error(e)}"

    try:
        os.makedirs(os.path.dirname(dest), mode=0o700, exist_ok=True)
        fd = os.open(dest, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
        with os.fdopen(fd, "wb") as f:
            f.write(data)
    except OSError as e:
        return f"下载失败: 写入文件出错 ({type(e).__name__}: {e})"

    return (
        f"已下载 {repo} — {path}\n"
        f"保存到: {dest}\n"
        f"ref={ref or 'default'}  | 大小 {len(data)} B  | sha={sha[:12] or 'N/A'}"
    ) + notice


def _grep_lines(text: str, regex: re.Pattern) -> list[tuple[int, str]]:
    return [(i, line) for i, line in enumerate(text.splitlines(), 1) if regex.search(line)]


@mcp.tool(structured_output=False)
async def grep(
    repo: Annotated[str, Field(description="仓库名，格式 owner/name，例如 'JetBrains/kotlin'")],
    path: Annotated[str, Field(description="文件路径，例如 'libraries/stdlib/src/kotlin/Library.kt'")],
    pattern: Annotated[str, Field(description="正则表达式，例如 'fun\\s+Any'")],
    ref: Annotated[str | None, Field(description="分支、标签或 commit SHA。不传则使用仓库默认分支")] = None,
    ignore_case: Annotated[bool, Field(description="是否忽略大小写，默认 false")] = False,
    limit: Annotated[int, Field(description="最多返回的匹配行数，默认 50，最大 200")] = 50,
) -> str:
    """在仓库中的单个文件内搜索文本。

    按行匹配正则表达式，返回匹配的行号和整行内容；行号可直接用于 read_code 的 start_line。"""
    limit = max(1, min(int(limit), 200))
    try:
        regex = re.compile(pattern, re.IGNORECASE if ignore_case else 0)
    except re.error as e:
        return f"grep 失败: 无效的正则表达式（{e}）"

    client = _client()
    notice = await _archived_notice(client, repo)
    try:
        data, sha, size = await _fetch_file(client, repo, path, ref, max_bytes=GREP_MAX_BYTES)
    except _ToolError as e:
        return f"grep 失败: {e}"
    except Exception as e:
        return f"grep 失败: {_transport_error(e)}"

    if len(data) > GREP_MAX_BYTES:
        return (
            f"grep 失败: 文件过大（{len(data)} B，上限 {GREP_MAX_BYTES // (1024 * 1024)} MiB），"
            "请用 download 下载后本地搜索"
        )
    if b"\x00" in data[:4096]:
        return f"grep 失败: '{path}' 是二进制文件"

    text = data.decode("utf-8", errors="replace")
    try:
        matches = await asyncio.wait_for(
            asyncio.to_thread(_grep_lines, text, regex), timeout=GREP_TIMEOUT
        )
    except asyncio.TimeoutError:
        return f"grep 失败: 正则匹配超时（>{GREP_TIMEOUT:.0f}s），请简化 pattern"
    if not matches:
        return f"在 {repo} — {path} 中未找到匹配 '{pattern}' 的行。" + notice

    shown = matches[:limit]
    width = len(str(shown[-1][0]))
    out = [
        f"# {repo} — {path}（匹配 {len(matches)} 行，显示前 {len(shown)} 条）",
        f"ref={ref or 'default'}  | 共 {len(text.splitlines())} 行  | sha={sha[:12] or 'N/A'}  | size={size}",
        "",
    ]
    out.extend(f"{i:>{width}} | {line}" for i, line in shown)
    if len(matches) > limit:
        out.append(f"\n... 还有 {len(matches) - limit} 行匹配，可用 limit 调整")
    return "\n".join(out) + notice


if __name__ == "__main__":
    mcp.run(
        transport="streamable-http",
        host=str(CONFIG["host"]),
        port=int(CONFIG["port"]),
    )
