#!/usr/bin/env node
/**
 * wb-unpack —— 解包并对比 WorkBuddy 安装包 / app.asar，回答「这次更新改了什么」。
 *
 * 为什么需要它：客户端的更新说明是 SPA 页面，静态抓不到；而真正的事实都在
 * 安装包里的文件表上。Electron 的 asar 头部给每个文件带上 size + SHA256，
 * 所以**不必要把 20 万个文件解出来**，读两个头部就能逐文件 diff。
 *
 * 用法：
 *   node tools/wb-unpack.mjs list  <app.asar> [--grep 正则] [--top N]
 *   node tools/wb-unpack.mjs diff  <旧 app.asar> <新 app.asar> [--top N]
 *   node tools/wb-unpack.mjs extract <app.asar> <包内路径> <输出目录>
 *   node tools/wb-unpack.mjs installer <安装包.exe> [--out 目录]
 *
 * 安装包说明：桌面版是 NSIS（7z 压缩块），需要 7-Zip。本工具会先找 PATH、
 * 再找常见安装位置；找不到就明确报错，而不是猜一个「大概解开了」。
 * app.asar 本身不需要任何外部工具。
 */

import fs from 'node:fs';
import path from 'node:path';
import { createHash } from 'node:crypto';
import { execFileSync } from 'node:child_process';

function fail(msg) {
  console.error(`✗ ${msg}`);
  process.exit(1);
}

/** 读取 asar 头部。Electron 的格式：[uint32 4][uint32 size][uint32 4][uint32 jsonLen][json] */
function readAsarHeader(asarPath) {
  let fd;
  try {
    fd = fs.openSync(asarPath, 'r');
  } catch (e) {
    fail(`打不开 ${asarPath}: ${e.message}`);
  }
  try {
    const head = Buffer.alloc(16);
    fs.readSync(fd, head, 0, 16, 0);
    const jsonLen = head.readUInt32LE(12);
    if (!jsonLen || jsonLen > 64 * 1024 * 1024) fail(`头部长度异常（${jsonLen}），不是合法 asar`);
    const buf = Buffer.alloc(jsonLen);
    fs.readSync(fd, buf, 0, jsonLen, 16);
    return { header: JSON.parse(buf.toString('utf8')), headerSize: jsonLen };
  } finally {
    fs.closeSync(fd);
  }
}

/** 展开文件表：路径、大小、偏移、是否 unpacked、SHA256（有就带上，diff 靠它） */
function flatten(asarPath) {
  const { header, headerSize } = readAsarHeader(asarPath);
  // 数据区起点按 4 字节对齐：实测 16+headerSize 不是 4 的倍数，要补齐
  const dataStart = (16 + headerSize + 3) & ~3;
  const files = [];
  const walk = (node, prefix) => {
    for (const [name, v] of Object.entries(node.files || {})) {
      const full = `${prefix}/${name}`;
      if (v.files) {
        walk(v, full);
        continue;
      }
      files.push({
        path: full.replace(/^\/+/, ''),
        size: Number(v.size) || 0,
        offset: v.unpacked ? -1 : dataStart + Number(v.offset || 0),
        unpacked: !!v.unpacked,
        sha: v.integrity && v.integrity.hash ? String(v.integrity.hash) : ''
      });
    }
  };
  walk(header, '');
  return files;
}

function human(bytes) {
  if (bytes >= 1 << 20) return `${(bytes / (1 << 20)).toFixed(1)} MB`;
  if (bytes >= 1 << 10) return `${(bytes / 1024).toFixed(0)} KB`;
  return `${bytes} B`;
}

function cmdList(args) {
  const asar = args[0];
  if (!asar) fail('用法: list <app.asar> [--grep 正则] [--top N]');
  const reArg = argValue(args, '--grep');
  const top = Number(argValue(args, '--top') || 20);
  const re = reArg ? new RegExp(reArg, 'i') : null;
  const files = flatten(asar);
  const picked = re ? files.filter(f => re.test(f.path)) : files;
  console.log(`asar: ${asar}`);
  console.log(`文件数: ${files.length}  合计: ${human(files.reduce((s, f) => s + f.size, 0))}${re ? `  命中 /${reArg}/: ${picked.length}` : ''}`);
  for (const f of picked.sort((a, b) => b.size - a.size).slice(0, top)) {
    console.log(`  ${human(f.size).padStart(9)}  ${f.unpacked ? '[unpacked] ' : ''}${f.path}`);
  }
}

function argValue(args, name) {
  const i = args.indexOf(name);
  return i >= 0 ? args[i + 1] : '';
}

/**
 * 逐文件 diff。优先比 SHA256（asar 头部自带），没有就退化成比大小 + 偏移。
 * 顺带把 sandbox / cli 这类目录的版本号目录单独提出来——用户最关心的
 * 往往是「沙箱内核升到哪一版了」。
 */
function cmdDiff(args) {
  const [oldPath, newPath] = args;
  if (!oldPath || !newPath) fail('用法: diff <旧 app.asar> <新 app.asar> [--top N]');
  const top = Number(argValue(args, '--top') || 25);
  const before = new Map(flatten(oldPath).map(f => [f.path, f]));
  const after = new Map(flatten(newPath).map(f => [f.path, f]));

  const added = [];
  const removed = [];
  const changed = [];
  for (const [p, f] of after) {
    const b = before.get(p);
    if (!b) {
      added.push(f);
      continue;
    }
    const key = x => (x.sha ? x.sha : `${x.size}:${x.offset}`);
    if (key(b) !== key(f)) changed.push({ ...f, oldSize: b.size });
  }
  for (const [p, f] of before) if (!after.has(p)) removed.push(f);

  const sum = list => list.reduce((s, f) => s + f.size, 0);
  console.log(`旧: ${oldPath}  (${before.size} 个文件, ${human(sum([...before.values()]))})`);
  console.log(`新: ${newPath}  (${after.size} 个文件, ${human(sum([...after.values()]))})`);
  console.log(`\n新增 ${added.length} 个 / 删除 ${removed.length} 个 / 变更 ${changed.length} 个\n`);

  const section = (title, list, showOld) => {
    if (!list.length) return;
    console.log(`== ${title}（按体积，前 ${top}）==`);
    for (const f of [...list].sort((a, b) => b.size - a.size).slice(0, top)) {
      const delta = showOld && f.oldSize !== undefined ? `  ${human(f.oldSize)} → ${human(f.size)}` : `  ${human(f.size)}`;
      console.log(`  ${delta}  ${f.path}`);
    }
    console.log('');
  };
  section('新增', added, false);
  section('删除', removed, false);
  section('变更', changed, true);

  // 版本目录：sandbox/5.8.6、cli/xxx 之类，直接点名比让人翻文件表快
  const verDirs = list => [...new Set(list.map(f => {
    const m = f.path.match(/((?:sandbox|cli)\/.*?)(\d+\.\d+\.\d+)(?=\/)/);
    return m ? `${m[1]}${m[2]}` : '';
  }).filter(Boolean))].sort();
  const vb = verDirs([...before.values()]);
  const va = verDirs([...after.values()]);
  if (vb.length || va.length) {
    console.log('== 版本目录 ==');
    console.log(`  旧: ${vb.join(', ') || '（无）'}`);
    console.log(`  新: ${va.join(', ') || '（无）'}`);
  }
  const sandboxChanged = [...added, ...removed, ...changed].filter(f => /sandbox|sandbox-center/i.test(f.path));
  if (sandboxChanged.length) {
    console.log(`\n注：与沙箱相关的变化 ${sandboxChanged.length} 处——这正是「命令审计日志写多少」的来源，优先看它。`);
  }
}

function cmdExtract(args) {
  const [asar, inner, outDir] = args;
  if (!asar || !inner || !outDir) fail('用法: extract <app.asar> <包内路径> <输出目录>');
  const files = flatten(asar);
  const target = files.find(f => f.path === inner.replace(/^\/+/, '') || f.path.endsWith('/' + inner));
  if (!target) fail(`包内没有 ${inner}`);
  if (target.unpacked) fail(`${inner} 是 unpacked 的，直接去 app.asar.unpacked/ 下取，不用解包`);
  fs.mkdirSync(outDir, { recursive: true });
  const outPath = path.join(outDir, path.basename(target.path));
  const fd = fs.openSync(asar, 'r');
  try {
    const buf = Buffer.alloc(target.size);
    fs.readSync(fd, buf, 0, target.size, target.offset);
    fs.writeFileSync(outPath, buf);
  } finally {
    fs.closeSync(fd);
  }
  console.log(`✓ 已导出 ${human(target.size)} → ${outPath}`);
}

/** 找 7z：PATH 优先，再试常见安装位置。找不到就直说，不假装解开。 */
function find7z() {
  const candidates = [
    '7z', '7za',
    'C:/Program Files/7-Zip/7z.exe',
    'C:/Program Files (x86)/7-Zip/7z.exe',
    'D:/Tools/7-Zip/7z.exe',
    // 本机实测可用的两个「顺带装上的」7z：NVIDIA App 自带完整版，oopz 自带 7za
    'C:/Program Files/NVIDIA Corporation/NVIDIA App/7z.exe',
    'D:/Tools/oopz/7za.exe',
    'C:/Program Files/WinRAR/WinRAR.exe'
  ];
  for (const c of candidates) {
    if (c.includes('/')) {
      if (fs.existsSync(c)) return c;
      continue;
    }
    try {
      execFileSync(c, ['i'], { stdio: 'ignore' });
      return c;
    } catch {}
  }
  return '';
}

/** 校验安装包 SHA256（winget manifest 里带，用来确认下的不是半截包或被替换的包） */
function sha256Of(file) {
  const hash = createHash('sha256');
  const fd = fs.openSync(file, 'r');
  const buf = Buffer.alloc(4 << 20);
  try {
    let pos = 0;
    for (;;) {
      const n = fs.readSync(fd, buf, 0, buf.length, pos);
      if (!n) break;
      hash.update(buf.subarray(0, n));
      pos += n;
    }
  } finally {
    fs.closeSync(fd);
  }
  return hash.digest('hex');
}

function cmdInstaller(args) {
  const exe = args[0];
  if (!exe) fail('用法: installer <安装包.exe> [--out 目录] [--sha256 期望值]');
  if (!fs.existsSync(exe)) fail(`找不到安装包 ${exe}`);
  const outDir = argValue(args, '--out') || path.join(path.dirname(exe), path.basename(exe, path.extname(exe)) + '-unpacked');
  const wantSha = argValue(args, '--sha256');

  console.log(`安装包: ${exe}  (${human(fs.statSync(exe).size)})`);
  if (wantSha) {
    console.log('校验 SHA256 ...');
    const got = sha256Of(exe);
    if (got.toLowerCase() !== wantSha.trim().toLowerCase()) {
      fail(`SHA256 不匹配\n  期望 ${wantSha}\n  实际 ${got}\n（下载不完整或包被替换，别继续解）`);
    }
    console.log('✓ SHA256 一致');
  }

  const sevenZip = find7z();
  if (!sevenZip) {
    console.log('✗ 本机没找到 7-Zip。桌面版安装包是 NSIS（7z 压缩块），没有它解不开。');
    console.log('  装一个即可（winget install 7zip.7zip），或直接用已装的客户端目录做对比：');
    console.log('  node tools/wb-unpack.mjs diff <旧 app.asar> <新 app.asar>');
    process.exit(2);
  }
  console.log(`用 ${sevenZip} 解到 ${outDir} ...`);
  fs.mkdirSync(outDir, { recursive: true });
  execFileSync(sevenZip, ['x', '-y', `-o${outDir}`, exe], { stdio: 'inherit' });

  // electron-builder 的 NSIS 里还套一层 app-64.7z/$PLUGINSDIR，要再解一次
  const nested = [];
  const walkFor = (dir, re, sink) => {
    for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
      const full = path.join(dir, e.name);
      if (e.isDirectory()) walkFor(full, re, sink);
      else if (re.test(e.name)) sink.push(full);
    }
  };
  walkFor(outDir, /^app-(64|32)\.7z$|^app\.7z$/i, nested);
  for (const nz of nested) {
    const sub = path.join(outDir, 'payload');
    console.log(`再解一层: ${path.basename(nz)} → ${sub}`);
    fs.mkdirSync(sub, { recursive: true });
    try {
      execFileSync(sevenZip, ['x', '-y', `-o${sub}`, nz], { stdio: 'inherit' });
    } catch (e) {
      // 7z 对个别条目（常见是另一架构的 prebuilt，比如 win32-arm64 的 conpty）
      // 会返回 2，但其余文件已经解出来了。只要 app.asar 拿到就别当整体失败。
      console.log(`! 7z 返回 ${e.status}（个别条目解不开，通常是 arm64 预编译件），继续检查 app.asar`);
    }
  }

  const hits = [];
  walkFor(outDir, /app\.asar$/i, hits);
  if (!hits.length) {
    console.log('✗ 解开了，但没找到 app.asar：可能是新的打包格式，先看目录结构。');
    return;
  }
  for (const h of hits) {
    console.log(`\n✓ app.asar: ${h}`);
    cmdList([h, '--top', '6']);
  }
  console.log(`\n下一步：node tools/wb-unpack.mjs diff "D:/Tools/WorkBuddy/resources/app.asar" "${hits[0]}"`);
}

const [cmd, ...rest] = process.argv.slice(2);
switch (cmd) {
  case 'list': cmdList(rest); break;
  case 'diff': cmdDiff(rest); break;
  case 'extract': cmdExtract(rest); break;
  case 'installer': cmdInstaller(rest); break;
  default:
    console.log(`用法:
  node tools/wb-unpack.mjs list      <app.asar> [--grep 正则] [--top N]
  node tools/wb-unpack.mjs diff      <旧 app.asar> <新 app.asar> [--top N]
  node tools/wb-unpack.mjs extract   <app.asar> <包内路径> <输出目录>
  node tools/wb-unpack.mjs installer <安装包.exe> [--out 目录]`);
    process.exit(cmd ? 1 : 0);
}
