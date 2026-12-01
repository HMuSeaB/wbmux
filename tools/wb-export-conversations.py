#!/usr/bin/env python3
# wb-export-conversations.py — 把客户端的历史对话导出成「每个工作区一个 md」。
#
# 解决什么：
#   "工作区"下拉里堆着几十条会话，想清理又不敢删——正文散在
#   ~/.workbuddy/projects/<项目>/<会话>.jsonl 里，界面上只能一条条翻。
#   先导出成可检索的 md，删会话才没有后顾之忧。
#   注意：对话只存在本机（cloud_conversations 表只有元数据），删目录即删内容。
#
# 数据来源（都只读，先复制到临时目录再查 sqlite，避免碰 -wal）：
#   ~/.workbuddy/workbuddy.db                        会话标题、cwd、最后活动
#   ~/.workbuddy/projects/<项目>/<会话>.jsonl         正文：type=message，content[]
#
# 用法：
#   python tools/wb-export-conversations.py                     # 默认导出到 ~/Documents/wb-sessions
#   python tools/wb-export-conversations.py --out D:\notes\wb   # 指定目录
#   python tools/wb-export-conversations.py --since 2026-11-24  # 只导最近几天的
#   python tools/wb-export-conversations.py --max-chars 8000    # 单条消息上限（默认 4000）
#
# 输出：<out>/<项目名>.md（每个工作区一份）+ <out>/index.md（总目录）。
# 项目名取 projects/ 下的目录名，已经是 "d-4rchive-Code-wbmux" 这类可读形式。
import argparse
import datetime as dt
import json
import os
import shutil
import sqlite3
import sys
import tempfile
from pathlib import Path

SYSTEM_MARKERS = ("<system-reminder", "<user_info>", "<identity_context>")


def meta_titles(root: Path) -> dict:
    """从 workbuddy.db 取 {session_id: (标题, 自定义标题, 最后活动, cwd)}。"""
    src = root / "workbuddy.db"
    if not src.exists():
        return {}
    tmp = Path(tempfile.gettempdir()) / "wb-export-ro.db"
    shutil.copy2(src, tmp)
    con = sqlite3.connect(f"file:{tmp}?immutable=1", uri=True)
    out = {}
    try:
        for sid, title, custom, last, cwd in con.execute(
            "select id, title, custom_title, last_activity_at, cwd from sessions"
        ):
            out[sid] = (custom or title or "", last or 0, cwd or "")
    finally:
        con.close()
    return out


def clean_text(s: str) -> str:
    """去掉注入的系统提示块——它们占大头，对人的阅读毫无价值。

    这些块可能出现在开头（常见），也可能夹在正文中间（工具结果后面），
    所以按区间整体删，不能只处理"以它开头"的情况——第一版就是那样漏了，
    导出来的 md 里全是 memory 提醒和 user-context。
    """
    if not s:
        return ""
    out = []
    pos = 0
    while True:
        start = s.find("<system-reminder", pos)
        if start < 0:
            out.append(s[pos:])
            break
        out.append(s[pos:start])
        end = s.find("</system-reminder>", start)
        if end < 0:
            break
        pos = end + len("</system-reminder>")
    text = "".join(out)
    # 顺带清掉残留的空行堆叠，md 才不会被撑得虚高
    lines = [ln.rstrip() for ln in text.splitlines()]
    cleaned, blank = [], 0
    for ln in lines:
        if not ln.strip():
            blank += 1
            if blank > 1:
                continue
        else:
            blank = 0
        cleaned.append(ln)
    return "\n".join(cleaned).strip()


def part_text(part: dict) -> str:
    t = part.get("type", "")
    if t in ("input_text", "text", "output_text"):
        return clean_text(part.get("text") or "")
    if t == "tool_use":
        name = part.get("name") or "tool"
        args = json.dumps(part.get("input") or {}, ensure_ascii=False)
        return f"〔调用 {name}〕{args}"
    if t == "tool_result":
        body = part.get("content")
        if isinstance(body, list):
            body = " ".join(p.get("text", "") for p in body if isinstance(p, dict))
        body = clean_text(str(body or ""))
        return f"〔返回〕{body}"
    return ""


def read_session(path: Path, max_chars: int):
    """返回 (标题候选, [(role, text)])。坏行跳过——jsonl 可能被中断写坏。"""
    msgs = []
    first_user = ""
    with path.open(encoding="utf-8", errors="replace") as f:
        for line in f:
            line = line.strip()
            if not line:
                continue
            try:
                rec = json.loads(line)
            except json.JSONDecodeError:
                continue
            if rec.get("type") != "message":
                continue
            role = rec.get("role") or "?"
            chunks = []
            for part in rec.get("content") or []:
                txt = part_text(part)
                if txt:
                    chunks.append(txt)
            text = "\n".join(chunks).strip()
            if not text:
                continue
            if len(text) > max_chars:
                text = text[:max_chars] + f"\n…（截断，原长 {len(text)} 字符）"
            if role == "user" and not first_user:
                first_user = text.splitlines()[0][:60]
            msgs.append((role, text))
    return first_user, msgs


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--root", default=str(Path.home() / ".workbuddy"))
    ap.add_argument("--out", default=str(Path.home() / "Documents" / "wb-sessions"))
    ap.add_argument("--since", default="", help="只导该日期之后的会话，YYYY-MM-DD")
    ap.add_argument("--max-chars", type=int, default=4000)
    args = ap.parse_args()

    root = Path(args.root)
    out_dir = Path(args.out)
    out_dir.mkdir(parents=True, exist_ok=True)
    titles = meta_titles(root)
    since = None
    if args.since:
        since = dt.datetime.strptime(args.since, "%Y-%m-%d")

    projects_dir = root / "projects"
    if not projects_dir.is_dir():
        print(f"找不到 {projects_dir}", file=sys.stderr)
        return 1

    index_rows = []
    total_sessions = 0
    for proj in sorted(p for p in projects_dir.iterdir() if p.is_dir()):
        session_files = sorted(proj.glob("*.jsonl"))
        if not session_files:
            continue
        blocks = []
        for sf in session_files:
            if sf.name.endswith(".file-rollback.ndjson"):
                continue
            sid = sf.stem
            title, last_ms, cwd = titles.get(sid, ("", int(sf.stat().st_mtime * 1000), ""))
            when = dt.datetime.fromtimestamp(last_ms / 1000) if last_ms else dt.datetime.fromtimestamp(sf.stat().st_mtime)
            if since and when < since:
                continue
            fallback, msgs = read_session(sf, args.max_chars)
            if not msgs:
                continue
            name = title or fallback or "(无标题会话)"
            blocks.append(
                {
                    "sid": sid,
                    "title": name,
                    "when": when,
                    "cwd": cwd,
                    "msgs": msgs,
                }
            )

        if not blocks:
            continue
        blocks.sort(key=lambda b: b["when"], reverse=True)
        total_sessions += len(blocks)

        md = [f"# {proj.name}", ""]
        proj_path = blocks[0]["cwd"] or ""
        if proj_path:
            md.append(f"- 工作目录：`{proj_path}`")
        md.append(f"- 会话数：{len(blocks)}")
        md.append(f"- 时间范围：{blocks[-1]['when']:%Y-%m-%d} ~ {blocks[0]['when']:%Y-%m-%d}")
        md.append(f"- 导出时间：{dt.datetime.now():%Y-%m-%d %H:%M}")
        md.append("")
        for b in blocks:
            md.append(f"## {b['title']}")
            md.append("")
            md.append(f"`{b['sid'][:8]}` · {b['when']:%Y-%m-%d %H:%M} · {len(b['msgs'])} 条消息")
            md.append("")
            for role, text in b["msgs"]:
                label = {"user": "**我**", "assistant": "**助手**"}.get(role, f"**{role}**")
                md.append(f"{label}：")
                md.append("")
                md.append(text)
                md.append("")
            md.append("---")
            md.append("")

        target = out_dir / f"{proj.name}.md"
        target.write_text("\n".join(md), encoding="utf-8")
        size_kb = target.stat().st_size / 1024
        index_rows.append((proj.name, len(blocks), f"{size_kb:.0f} KB", f"{blocks[-1]['when']:%m-%d} ~ {blocks[0]['when']:%m-%d}"))
        print(f"✓ {proj.name}: {len(blocks)} 个会话 → {target.name} ({size_kb:.0f} KB)")

    index = ["# 对话导出索引", "", f"导出时间：{dt.datetime.now():%Y-%m-%d %H:%M}", "",
             f"共 {len(index_rows)} 个工作区、{total_sessions} 个会话。", "",
             "| 工作区 | 会话数 | 大小 | 时间范围 |", "|---|---|---|---|"]
    for name, n, size, rng in index_rows:
        index.append(f"| [{name}]({name}.md) | {n} | {size} | {rng} |")
    (out_dir / "index.md").write_text("\n".join(index), encoding="utf-8")
    print(f"\n共导出 {total_sessions} 个会话 → {out_dir}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
