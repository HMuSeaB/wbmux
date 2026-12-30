#!/usr/bin/env python3
"""wb-cdp-unlock.py —— 恢复 WorkBuddy 5.14+ 的 --remote-debugging-port（wbmux 注入面板前置）。

背景（2026-12-25 实测 5.14.1）：
  app.asar 内 main/index.js 的 applyCliCommandLineSwitches() 会在启动时剥掉
  --remote-debugging-port / --remote-debugging-pipe 等调试开关
  （stripBlockedDebugLaunchArgs），所以 wbmux 的注入守护找不到任何 CDP 端口，
  顶栏面板与 theme.css 都挂不上。

本脚本只做一处同长度替换：
  `!re.t()&&!l.Q()`  →  `!1/*devunlock*/`（常量 false，跳过剥离）
并同步：
  - asar 头部里 main/index.js 的 integrity 哈希（Electron 完整校验用）
  - resources/install-manifest.json 里 resources/app.asar 的 sha256 / hashesRefreshedAt

不改变文件长度与任何偏移。改动前把原 app.asar / manifest 备份到备份目录，可 --restore。
升级/重装客户端后补丁会丢失，重跑一次即可（幂等）。
"""
import argparse
import hashlib
import json
import shutil
import struct
import sys
from datetime import datetime, timezone
from pathlib import Path

# Windows 控制台默认 GBK：输出非 GBK 字符（如 ✓）会抛 UnicodeEncodeError，
# 导致"补丁已写完但脚本报失败"。统一转 UTF-8 并容错。
try:
    sys.stdout.reconfigure(encoding="utf-8", errors="replace")
    sys.stderr.reconfigure(encoding="utf-8", errors="replace")
except Exception:
    pass

# 警告：单独改 app.asar 会让 Electron 的 asar 完整性校验失败（期望的头部哈希
# 嵌在 WorkBuddy-app.exe 的资源里，见 docs §8.4）。脚本默认拒绝写入，除非
# 明确传 --force-asar-only（仅用于分析；不要用于日常启动）。

PATTERN = b"!re.t()&&!l.Q()"
REPLACEMENT = b"!1/*devunlock*/"
MARK = b"/*devunlock*/"
assert len(PATTERN) == len(REPLACEMENT) == 15

DEFAULT_ROOT = r"D:\Tools\WorkBuddy"


def latest_resources(root: Path) -> Path:
    vdir = root / "versions"
    if not vdir.is_dir():
        raise SystemExit(f"找不到 {vdir}（不是 5.13+ 的安装布局？）")
    vers = []
    for d in vdir.iterdir():
        if not d.is_dir():
            continue
        parts = d.name.split(".")
        if all(p.isdigit() for p in parts):
            vers.append((tuple(int(p) for p in parts), d))
    if not vers:
        raise SystemExit(f"{vdir} 下没有版本目录")
    vers.sort()
    res = vers[-1][1] / "resources"
    if not (res / "app.asar").is_file():
        raise SystemExit(f"找不到 {res / 'app.asar'}")
    return res


def read_header(f, asar_path: Path):
    head = f.read(16)
    if len(head) < 16:
        raise SystemExit("不是合法 asar（头部不足 16 字节）")
    jl = struct.unpack("<I", head[12:16])[0]
    hdr = f.read(jl)
    root = json.loads(hdr.decode("utf-8"))
    data_start = (16 + jl + 3) & ~3
    return hdr, root, data_start


def get_entry(root, path: str):
    node = root
    for part in path.split("/"):
        node = node["files"][part]
    return node


def sha256_file(p: Path) -> str:
    h = hashlib.sha256()
    with open(p, "rb") as fp:
        for chunk in iter(lambda: fp.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def unlock(res_dir: Path, backup_dir: Path, dry_run: bool, unsafe: bool = False) -> None:
    asar = res_dir / "app.asar"
    manifest_p = res_dir / "install-manifest.json"
    backup_dir.mkdir(parents=True, exist_ok=True)
    bak_asar = backup_dir / "app.asar.orig"
    bak_manifest = backup_dir / "install-manifest.json.orig"

    with open(asar, "r+b") as f:
        hdr, root, data_start = read_header(f, asar)
        ent = get_entry(root, "main/index.js")
        off = int(ent["offset"])
        size = int(ent["size"])
        f.seek(data_start + off)
        content = f.read(size)
        if len(content) != size:
            raise SystemExit("读 main/index.js 失败（长度不符）")

        if content.count(MARK) == 1 and PATTERN not in content:
            print("[=] 已解锁过（找到 /*devunlock*/），跳过")
            return
        if content.count(PATTERN) != 1:
            print(f"[!] 在 main/index.js 里找到 {content.count(PATTERN)} 处剥离条件"
                  f"（预期 1 处）。这个版本可能改过代码，不做修改。")
            raise SystemExit(2)

        old_hash = hashlib.sha256(content).hexdigest()
        ent_old_hash = (ent.get("integrity") or {}).get("hash", "")
        if ent_old_hash and ent_old_hash.lower() != old_hash:
            print(f"[!] asar 头 integrity 与内容哈希不一致（{ent_old_hash[:12]}… vs {old_hash[:12]}…），"
                  f"可能已被别的工具改过，仍按内容哈希更新。")

        new_content = content.replace(PATTERN, REPLACEMENT)
        assert len(new_content) == size
        new_hash = hashlib.sha256(new_content).hexdigest()

        # 头部里该文件的 integrity.hash / blocks[0] 都可能出现旧哈希；只替换头部 JSON 文本里
        # 与旧内容哈希相同的十六进制串（64 位十六进制，正常只有本文件的条目会命中）。
        hdr_text = hdr.decode("utf-8")
        if old_hash in hdr_text:
            new_hdr = hdr_text.replace(old_hash, new_hash).encode("utf-8")
        elif ent_old_hash and ent_old_hash in hdr_text:
            new_hdr = hdr_text.replace(ent_old_hash, new_hash).encode("utf-8")
        else:
            raise SystemExit("在 asar 头部找不到该文件的 integrity 哈希，放弃修改")
        assert len(new_hdr) == len(hdr), "头部长度变化，拒绝写入"
        # 自检：新头部仍是合法 JSON，且新哈希已就位
        json.loads(new_hdr.decode("utf-8"))

        print(f"[*] app.asar : {asar}")
        print(f"    被改文件 : main/index.js（{size} B）")
        print(f"    旧内容哈希: {old_hash}")
        print(f"    新内容哈希: {new_hash}")
        if dry_run:
            print("[dry-run] 不写盘")
            return
        if not unsafe:
            print("[!] 未写入：只改 app.asar 会触发 Electron 的 asar 完整性校验失败"
                  "（期望值嵌在 WorkBuddy-app.exe，单改 asar 导致客户端启动报 FATAL）。")
            print("    要做 CDP 解锁需同时更新 exe 内嵌哈希（见 docs §8.4）；"
                  "仅分析请加 --unsafe-asar-only。")
            raise SystemExit(3)

        if not bak_asar.exists():
            shutil.copy2(asar, bak_asar)
        if not bak_manifest.exists():
            shutil.copy2(manifest_p, bak_manifest)

        f.seek(16)
        f.write(new_hdr)
        f.seek(data_start + off)
        f.write(new_content)
        f.flush()

    # 回读校验
    with open(asar, "rb") as f:
        hdr2, root2, ds2 = read_header(f, asar)
        e2 = get_entry(root2, "main/index.js")
        f.seek(ds2 + int(e2["offset"]))
        c2 = f.read(int(e2["size"]))
        assert c2.count(MARK) == 1 and PATTERN not in c2
        assert e2["integrity"]["hash"] == new_hash
        assert c2 == new_content

    new_asar_hash = sha256_file(asar)
    manifest = json.loads(manifest_p.read_text(encoding="utf-8-sig"))
    entry = manifest["entries"]["resources/app.asar"]
    print(f"[*] manifest : resources/app.asar {entry['sha256'][:16]}… -> {new_asar_hash[:16]}…")
    entry["sha256"] = new_asar_hash
    entry["size"] = asar.stat().st_size
    manifest["hashesRefreshedAt"] = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.") + \
        f"{datetime.now(timezone.utc).microsecond // 1000:03d}Z"
    manifest_p.write_text(json.dumps(manifest, ensure_ascii=False, indent=1), encoding="utf-8")
    print(f"[✓] 已解锁 CDP 启动开关；备份在 {backup_dir}")


def restore(res_dir: Path, backup_dir: Path) -> None:
    asar = res_dir / "app.asar"
    manifest_p = res_dir / "install-manifest.json"
    bak_asar = backup_dir / "app.asar.orig"
    bak_manifest = backup_dir / "install-manifest.json.orig"
    if not bak_asar.exists() or not bak_manifest.exists():
        raise SystemExit(f"备份不存在: {backup_dir}")
    shutil.copy2(bak_asar, asar)
    shutil.copy2(bak_manifest, manifest_p)
    print(f"[✓] 已从 {backup_dir} 还原 app.asar 与 install-manifest.json")


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--root", default=DEFAULT_ROOT, help=f"WorkBuddy 安装根目录（默认 {DEFAULT_ROOT}）")
    ap.add_argument("--backup-dir", default=r"D:\4rchive\Backups\WorkBuddy-cdp-unlock",
                    help="原文件备份目录")
    ap.add_argument("--dry-run", action="store_true")
    ap.add_argument("--restore", action="store_true", help="还原备份")
    ap.add_argument("--unsafe-asar-only", action="store_true",
                    help="只改 app.asar（会让 Electron 完整性校验失败，别用于启动）")
    args = ap.parse_args()

    root = Path(args.root)
    if not root.is_dir():
        print(f"[!] 安装目录不存在: {root}")
        return 1
    res = latest_resources(root)
    print(f"[*] 目标资源目录: {res}")
    if args.restore:
        restore(res, Path(args.backup_dir))
    else:
        unlock(res, Path(args.backup_dir), args.dry_run, args.unsafe_asar_only)
    return 0


if __name__ == "__main__":
    sys.exit(main())
