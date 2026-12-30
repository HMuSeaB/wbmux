'use strict';

// wbmux 记忆库 —— 把本机 AI 助手的会话原始日志原样收进一个 SQLite 库（FTS5 全文检索）。
//
// 用法：ELECTRON_RUN_AS_NODE=1 <客户端主程序> memory.js <spec.json>
//
// spec.cmd:
//   index   {cmd:"index", dbPath, sources:[{source, files:[...]}]}
//   stats   {cmd:"stats", dbPath}
//   search  {cmd:"search", dbPath, query, source?, sessionId?, limit?}
//   read    {cmd:"read", dbPath, ids?, sessionId?, limit?, includeRaw?, maxText?}
//   query   {cmd:"query", dbPath, sql, limit?}
//
// 输出：stdout 最后一行是一条 JSON（成功是结果对象，失败是 {error}）。
//
// 为什么读取/解析/写库都放在 Node 侧：330MB 的原始日志如果先传回 Go 再传回来
// 要序列化两遍；直接在 Node 里读文件、一个事务写完最快。Go 侧只负责发现文件
// 与组织结果。运行时借客户端主程序的 Node 22（node:sqlite，SQLite 3.50，
// 自带 FTS5 与 trigram 分词器），与 internal/migrate 的数据库桥同一思路。

const fs = require('fs');
const path = require('path');

function emit(obj) {
  process.stdout.write(JSON.stringify(obj));
}

function fail(msg) {
  emit({ error: String(msg) });
  process.exit(1);
}

function openDb(dbPath, readOnly) {
  let DatabaseSync;
  try {
    DatabaseSync = require('node:sqlite').DatabaseSync;
  } catch (e) {
    fail('当前客户端不支持 node:sqlite（需要 WorkBuddy 5.13+ 的安装）：' + e.message);
  }
  let db;
  try {
    db = new DatabaseSync(dbPath, readOnly ? { readOnly: true } : {});
  } catch (e) {
    fail('打开记忆库失败：' + e.message);
  }
  if (!readOnly) {
    try { db.exec('PRAGMA journal_mode = WAL'); } catch (_) {}
    try { db.exec('PRAGMA synchronous = NORMAL'); } catch (_) {}
  }
  try { db.exec('PRAGMA busy_timeout = 5000'); } catch (_) {}
  return db;
}

function dbExists(p) {
  try {
    return fs.statSync(p).isFile();
  } catch (_) {
    return false;
  }
}

// 表结构。
//
// events 保存每个 jsonl 行的原始内容（raw，无损）与提取出的可检索文本（text）；
// events_fts 是外部内容表（content='events'），trigram 分词器按 3 字符子串建索引——
// unicode61 会把一整段连续汉字当成一个 token，中文对话基本没法搜，trigram 可以
// 任意 3 字以上的子串匹配，中英文一视同仁。1-2 字的短查询在 search 里退回 LIKE。
//
// files 记录每个文件索引到哪个字节偏移（offset）与第几行（lines），用于增量。
const SCHEMA = [
  `CREATE TABLE IF NOT EXISTS files (
     path TEXT PRIMARY KEY,
     source TEXT NOT NULL,
     size INTEGER NOT NULL DEFAULT 0,
     mtime INTEGER NOT NULL DEFAULT 0,
     offset INTEGER NOT NULL DEFAULT 0,
     lines INTEGER NOT NULL DEFAULT 0,
     indexed_at INTEGER NOT NULL DEFAULT 0,
     error TEXT NOT NULL DEFAULT ''
   )`,
  `CREATE TABLE IF NOT EXISTS events (
     id INTEGER PRIMARY KEY AUTOINCREMENT,
     source TEXT NOT NULL,
     session_id TEXT NOT NULL,
     project TEXT NOT NULL DEFAULT '',
     ts INTEGER NOT NULL DEFAULT 0,
     role TEXT NOT NULL DEFAULT '',
     kind TEXT NOT NULL DEFAULT '',
     text TEXT NOT NULL DEFAULT '',
     raw TEXT NOT NULL,
     file TEXT NOT NULL,
     line INTEGER NOT NULL
   )`,
  `CREATE INDEX IF NOT EXISTS idx_events_session ON events(session_id)`,
  `CREATE INDEX IF NOT EXISTS idx_events_file ON events(file)`,
  `CREATE INDEX IF NOT EXISTS idx_events_ts ON events(ts)`,
  `CREATE VIRTUAL TABLE IF NOT EXISTS events_fts USING fts5(text, content='events', content_rowid='id', tokenize='trigram')`,
];

// 只有 >=3 个字符的文本才进 FTS 索引：trigram 对更短的串建不出 token，
// 而且删除（FTS5 'delete' 命令）必须与插入用同一判定，否则索引里会留残条。
function shouldIndex(text) {
  return typeof text === 'string' && text.trim().length >= 3;
}

function truncate(s, n) {
  s = String(s || '');
  return s.length > n ? s.slice(0, n) + '…' : s;
}

// ---------- 文本提取 ----------

// contentText 把 message.content（字符串或 block 数组）拼成可检索文本。
function contentText(content) {
  if (typeof content === 'string') return content;
  if (Array.isArray(content)) {
    const parts = [];
    for (const c of content) {
      const t = blockText(c);
      if (t) parts.push(t);
    }
    return parts.join('\n');
  }
  if (content && typeof content === 'object') return blockText(content);
  return '';
}

function blockText(c) {
  if (typeof c === 'string') return c;
  if (!c || typeof c !== 'object') return '';
  if (typeof c.text === 'string') return c.text;
  if (typeof c.thinking === 'string') return c.thinking;
  if (c.type === 'tool_use') {
    return (c.name || '') + '\n' + JSON.stringify(c.input || {});
  }
  if (c.type === 'tool_result') return contentText(c.content);
  if (c.content !== undefined) return contentText(c.content);
  return '';
}

function tsOf(o) {
  const t = o && o.timestamp;
  if (typeof t === 'number' && isFinite(t)) return Math.round(t);
  if (typeof t === 'string' && t) {
    const n = Date.parse(t);
    if (!isNaN(n)) return n;
  }
  return 0;
}

// extractEvent 从一行 JSON 里提取 {role, kind, text}。
//
// 两套格式：
//   WorkBuddy 国内/国际：type = message(user/assistant) / reasoning / function_call /
//                         function_call_result / ai-title ...
//   Claude Code：       type = user / assistant（正文在 message.content 里，含
//                         text / thinking / tool_use / tool_result），summary ...
// 认不出的类型原样入库（raw 无损），text 留空，不进 FTS。
function extractEvent(o) {
  const t = String(o && o.type || '');
  if (!o || typeof o !== 'object') return { role: '', kind: 'unknown', text: '' };

  if (t === 'message') {
    const role = String(o.role || '');
    return { role, kind: role ? 'message:' + role : 'message', text: contentText(o.content) };
  }
  if (t === 'reasoning') {
    let text = contentText(o.rawContent);
    if (!text) text = contentText(o.content);
    return { role: 'assistant', kind: 'reasoning', text };
  }
  if (t === 'function_call') {
    let args = o.arguments;
    if (typeof args !== 'string') {
      try { args = JSON.stringify(args || {}); } catch (_) { args = String(args || ''); }
    }
    return { role: 'assistant', kind: 'tool_call', text: (o.name || '') + '\n' + args };
  }
  if (t === 'function_call_result') {
    let out = '';
    if (typeof o.output === 'string') out = o.output;
    else if (o.output && typeof o.output === 'object' && typeof o.output.text === 'string') out = o.output.text;
    else if (o.output !== undefined) {
      try { out = JSON.stringify(o.output); } catch (_) { out = String(o.output); }
    }
    return { role: 'tool', kind: 'tool_result', text: (o.name || '') + '\n' + out };
  }
  if (t === 'ai-title') {
    return { role: 'meta', kind: 'title', text: String(o.aiTitle || '') };
  }

  // Claude Code
  if ((t === 'user' || t === 'assistant') && o.message && typeof o.message === 'object') {
    const role = String(o.message.role || t);
    return { role, kind: 'message:' + role, text: contentText(o.message.content) };
  }
  if (t === 'summary' && typeof o.summary === 'string') {
    return { role: 'meta', kind: 'summary', text: o.summary };
  }

  return { role: '', kind: t || 'unknown', text: '' };
}

// ---------- index ----------

function deleteFileEvents(db, file) {
  const rows = db.prepare('SELECT id, text FROM events WHERE file = ?').all(file);
  const delFts = db.prepare("INSERT INTO events_fts(events_fts, rowid, text) VALUES('delete', ?, ?)");
  db.exec('BEGIN IMMEDIATE');
  try {
    for (const r of rows) {
      if (shouldIndex(r.text)) delFts.run(r.id, r.text);
    }
    db.prepare('DELETE FROM events WHERE file = ?').run(file);
    db.exec('COMMIT');
  } catch (e) {
    db.exec('ROLLBACK');
    throw e;
  }
}

function indexFile(db, stmts, source, file) {
  let stat;
  try {
    stat = fs.statSync(file);
  } catch (e) {
    return { indexed: false, events: 0, skipped: 0, error: e.message };
  }

  const prev = stmts.getFile.get(file);
  let start = 0;
  let prevLines = 0;
  if (prev) {
    if (stat.size >= prev.offset) {
      start = prev.offset;
      prevLines = prev.lines;
    } else {
      // 文件被截断或重写（变小）→ 丢弃该文件旧事件，从头重来。
      deleteFileEvents(db, file);
    }
  }
  if (stat.size <= start) {
    stmts.putFile.run(file, source, stat.size, Math.round(stat.mtimeMs), start, prevLines, Date.now(), '');
    return { indexed: false, events: 0, skipped: 0 };
  }

  const len = stat.size - start;
  const buf = Buffer.alloc(len);
  const fd = fs.openSync(file, 'r');
  try {
    fs.readSync(fd, buf, 0, len, start);
  } finally {
    fs.closeSync(fd);
  }

  // 只消费到最后一个换行：末行可能还在一半被写入，留着下轮再读（offset 不前进）。
  let end = buf.lastIndexOf(0x0a) + 1;
  if (end === 0) {
    const whole = buf.toString('utf8').trim();
    if (whole) {
      try { JSON.parse(whole); end = buf.length; } catch (_) { end = 0; }
    }
  }
  if (end === 0) {
    return { indexed: false, events: 0, skipped: 0 };
  }

  const lines = buf.subarray(0, end).toString('utf8').split('\n');
  if (lines.length && lines[lines.length - 1] === '') lines.pop();

  let inserted = 0;
  let skipped = 0;
  const fallbackSession = path.basename(file).replace(/\.jsonl$/i, '');
  db.exec('BEGIN IMMEDIATE');
  try {
    for (let i = 0; i < lines.length; i++) {
      const ln = lines[i].replace(/\r$/, '');
      if (!ln.trim()) continue;
      let o;
      try {
        o = JSON.parse(ln);
      } catch (_) {
        skipped++;
        continue;
      }
      if (!o || typeof o !== 'object') {
        skipped++;
        continue;
      }
      const ex = extractEvent(o);
      let sid = String(o.sessionId || o.session_id || '').trim();
      if (!sid) sid = fallbackSession;
      const project = String(o.cwd || '').trim();
      const r = stmts.insEvent.run(
        String(source), sid, project, tsOf(o), ex.role || '', ex.kind || '',
        ex.text || '', ln, file, prevLines + i + 1
      );
      if (shouldIndex(ex.text)) {
        stmts.insFts.run(Number(r.lastInsertRowid), ex.text);
      }
      inserted++;
    }
    db.exec('COMMIT');
  } catch (e) {
    db.exec('ROLLBACK');
    throw e;
  }

  stmts.putFile.run(
    file, source, stat.size, Math.round(stat.mtimeMs), start + end,
    prevLines + lines.length, Date.now(), ''
  );
  return { indexed: true, events: inserted, skipped };
}

function cmdIndex(spec) {
  const t0 = Date.now();
  const db = openDb(spec.dbPath, false);
  for (const sql of SCHEMA) db.exec(sql);

  const stmts = {
    getFile: db.prepare('SELECT size, mtime, offset, lines FROM files WHERE path = ?'),
    putFile: db.prepare(
      'INSERT INTO files(path, source, size, mtime, offset, lines, indexed_at, error) VALUES (?,?,?,?,?,?,?,?) ' +
      'ON CONFLICT(path) DO UPDATE SET source=excluded.source, size=excluded.size, mtime=excluded.mtime, ' +
      'offset=excluded.offset, lines=excluded.lines, indexed_at=excluded.indexed_at, error=excluded.error'
    ),
    insEvent: db.prepare(
      'INSERT INTO events(source, session_id, project, ts, role, kind, text, raw, file, line) VALUES (?,?,?,?,?,?,?,?,?,?)'
    ),
    insFts: db.prepare('INSERT INTO events_fts(rowid, text) VALUES (?, ?)'),
  };

  const out = {
    scannedFiles: 0, indexedFiles: 0, newEvents: 0, skippedLines: 0,
    durationMs: 0, dbPath: spec.dbPath, dbSizeBytes: 0,
  };
  const sources = Array.isArray(spec.sources) ? spec.sources : [];
  for (const src of sources) {
    const files = Array.isArray(src && src.files) ? src.files : [];
    for (const f of files) {
      out.scannedFiles++;
      let r;
      try {
        r = indexFile(db, stmts, String(src.source || ''), String(f));
      } catch (e) {
        r = { indexed: false, events: 0, skipped: 0, error: e.message };
      }
      if (r.error) {
        try {
          stmts.putFile.run(String(f), String(src.source || ''), 0, 0, 0, 0, Date.now(), String(r.error).slice(0, 300));
        } catch (_) {}
        continue;
      }
      if (r.indexed) out.indexedFiles++;
      out.newEvents += r.events || 0;
      out.skippedLines += r.skipped || 0;
    }
  }

  try { db.exec('PRAGMA wal_checkpoint(PASSIVE)'); } catch (_) {}
  db.close();
  out.durationMs = Date.now() - t0;
  try { out.dbSizeBytes = fs.statSync(spec.dbPath).size; } catch (_) {}
  emit(out);
}

// ---------- stats ----------

function cmdStats(spec) {
  const out = {
    exists: false, dbPath: spec.dbPath, dbSizeBytes: 0,
    events: 0, sessions: 0, files: 0, firstTs: 0, lastTs: 0,
    sources: [], recent: [],
  };
  if (!dbExists(spec.dbPath)) return emit(out);
  out.exists = true;
  try { out.dbSizeBytes = fs.statSync(spec.dbPath).size; } catch (_) {}
  try { out.dbSizeBytes += fs.statSync(spec.dbPath + '-wal').size; } catch (_) {}

  const db = openDb(spec.dbPath, true);
  const g = (sql) => db.prepare(sql).get();
  out.events = Number(g('SELECT COUNT(*) AS n FROM events').n || 0);
  out.sessions = Number(g('SELECT COUNT(DISTINCT session_id) AS n FROM events').n || 0);
  out.files = Number(g('SELECT COUNT(*) AS n FROM files WHERE offset > 0').n || 0);
  const range = g('SELECT MIN(ts) AS a, MAX(ts) AS b FROM events WHERE ts > 0') || {};
  out.firstTs = Number(range.a || 0);
  out.lastTs = Number(range.b || 0);

  const srcs = db.prepare(
    'SELECT source, COUNT(DISTINCT session_id) AS sessions, COUNT(*) AS events FROM events GROUP BY source ORDER BY events DESC'
  ).all();
  out.sources = srcs.map((r) => ({
    source: String(r.source || ''), sessions: Number(r.sessions || 0), events: Number(r.events || 0),
  }));

  const recent = db.prepare(
    'SELECT session_id, source, MAX(project) AS project, COUNT(*) AS events, MIN(ts) AS first_ts, MAX(ts) AS last_ts ' +
    'FROM events GROUP BY session_id ORDER BY last_ts DESC LIMIT 8'
  ).all();
  const titleStmt = db.prepare(
    "SELECT text FROM events WHERE session_id = ? AND kind IN ('title','summary') AND text <> '' ORDER BY id DESC LIMIT 1"
  );
  out.recent = recent.map((r) => {
    const tr = titleStmt.get(r.session_id);
    return {
      sessionId: String(r.session_id || ''),
      source: String(r.source || ''),
      project: String(r.project || ''),
      title: tr ? String(tr.text || '') : '',
      events: Number(r.events || 0),
      firstTs: Number(r.first_ts || 0),
      lastTs: Number(r.last_ts || 0),
    };
  });
  db.close();
  emit(out);
}

// ---------- search ----------

function likePattern(t) {
  return '%' + String(t).replace(/[\\%_]/g, '\\$&') + '%';
}

function makeSnippet(text, terms, width) {
  const flat = String(text || '').replace(/\s+/g, ' ').trim();
  if (!flat) return '';
  const lower = flat.toLowerCase();
  let pos = -1;
  for (const t of terms) {
    const i = lower.indexOf(String(t).toLowerCase());
    if (i >= 0 && (pos < 0 || i < pos)) pos = i;
  }
  if (pos < 0) pos = 0;
  const start = Math.max(0, pos - Math.floor(width / 2));
  const end = Math.min(flat.length, start + width);
  return (start > 0 ? '…' : '') + flat.slice(start, end) + (end < flat.length ? '…' : '');
}

function cmdSearch(spec) {
  if (!dbExists(spec.dbPath)) fail('记忆库还不存在，先运行 wbmux memory index');
  const q = String(spec.query || '').trim();
  if (!q) fail('缺少检索词');
  const limit = Math.max(1, Math.min(50, parseInt(spec.limit, 10) || 8));
  const terms = q.split(/\s+/).filter(Boolean);
  const longTerms = terms.filter((t) => Array.from(t).length >= 3);
  const shortTerms = terms.filter((t) => Array.from(t).length < 3);

  const db = openDb(spec.dbPath, true);
  const conds = [];
  const args = [];
  let mode = 'fts';

  if (spec.source) {
    conds.push('e.source = ?');
    args.push(String(spec.source));
  }
  if (spec.sessionId) {
    conds.push('e.session_id = ?');
    args.push(String(spec.sessionId));
  }

  let from;
  const where = [];
  let whereArgs = [];
  if (longTerms.length) {
    from = 'FROM events_fts JOIN events e ON e.id = events_fts.rowid';
    where.push('events_fts MATCH ?');
    whereArgs.push(longTerms.map((t) => '"' + t.replace(/"/g, '""') + '"').join(' AND '));
    for (const t of shortTerms) {
      where.push("e.text LIKE ? ESCAPE '\\'");
      whereArgs.push(likePattern(t));
    }
  } else {
    mode = 'like';
    from = 'FROM events e';
    // 没有 >=3 字的词：把整串当作子串（含空格）模糊匹配。
    where.push("e.text LIKE ? ESCAPE '\\'");
    whereArgs.push(likePattern(q));
  }
  for (const c of conds) where.push(c);
  whereArgs = whereArgs.concat(args);
  const whereSQL = where.length ? ' WHERE ' + where.join(' AND ') : '';

  const totalRow = db.prepare('SELECT COUNT(*) AS n ' + from + whereSQL).get(...whereArgs);
  const total = Number(totalRow && totalRow.n || 0);
  const order = mode === 'fts' ? ' ORDER BY bm25(events_fts)' : ' ORDER BY e.ts DESC, e.id DESC';
  const rows = db.prepare(
    'SELECT e.id, e.source, e.session_id, e.project, e.ts, e.role, e.kind, e.text, e.file, e.line ' +
    from + whereSQL + order + ' LIMIT ?'
  ).all(...whereArgs, limit);

  const hits = rows.map((r) => ({
    id: Number(r.id),
    source: String(r.source || ''),
    sessionId: String(r.session_id || ''),
    project: String(r.project || ''),
    ts: Number(r.ts || 0),
    role: String(r.role || ''),
    kind: String(r.kind || ''),
    snippet: makeSnippet(r.text, longTerms.length ? terms : [q], 200),
    line: Number(r.line || 0),
    file: String(r.file || ''),
  }));
  db.close();
  emit({ query: q, mode, total, hits });
}

// ---------- read ----------

function cmdRead(spec) {
  if (!dbExists(spec.dbPath)) fail('记忆库还不存在，先运行 wbmux memory index');
  const db = openDb(spec.dbPath, true);
  const maxText = Math.max(200, Math.min(20000, parseInt(spec.maxText, 10) || 6000));
  const maxRaw = Math.max(200, Math.min(40000, parseInt(spec.maxRaw, 10) || 12000));
  const includeRaw = !!spec.includeRaw;
  const cols = 'id, source, session_id, project, ts, role, kind, text, ' + (includeRaw ? 'raw, ' : '') + 'file, line';

  let rows = [];
  const ids = Array.isArray(spec.ids) ? spec.ids.map(Number).filter((n) => Number.isInteger(n) && n > 0) : [];
  if (ids.length) {
    rows = db.prepare('SELECT ' + cols + ' FROM events WHERE id IN (' + ids.map(() => '?').join(',') + ') ORDER BY id').all(...ids);
  } else if (spec.sessionId) {
    const limit = Math.max(1, Math.min(100, parseInt(spec.limit, 10) || 20));
    rows = db.prepare('SELECT ' + cols + ' FROM events WHERE session_id = ? ORDER BY id LIMIT ?').all(String(spec.sessionId), limit);
  } else {
    fail('需要 ids 或 sessionId');
  }
  const events = rows.map((r) => {
    const o = {
      id: Number(r.id),
      source: String(r.source || ''),
      sessionId: String(r.session_id || ''),
      project: String(r.project || ''),
      ts: Number(r.ts || 0),
      role: String(r.role || ''),
      kind: String(r.kind || ''),
      text: truncate(r.text || '', maxText),
      file: String(r.file || ''),
      line: Number(r.line || 0),
    };
    if (includeRaw) o.raw = truncate(r.raw || '', maxRaw);
    return o;
  });
  db.close();
  emit({ events });
}

// ---------- query（只读 SQL） ----------

function cmdQuery(spec) {
  if (!dbExists(spec.dbPath)) fail('记忆库还不存在，先运行 wbmux memory index');
  let sql = String(spec.sql || '').trim().replace(/;\s*$/, '');
  if (!sql) fail('缺少 sql');
  if (sql.indexOf(';') >= 0) fail('只接受单条只读查询（不能包含分号分隔的多条语句）');
  if (!/^(select|with)\b/i.test(sql)) fail('只接受 SELECT / WITH 只读查询');
  const maxRows = Math.max(1, Math.min(500, parseInt(spec.limit, 10) || 200));

  // readOnly 连接：即使语句绕过上面的检查，SQLite 也会拒绝任何写入。
  const db = openDb(spec.dbPath, true);
  let rows;
  try {
    rows = db.prepare('SELECT * FROM (' + sql + ') LIMIT ' + (maxRows + 1)).all();
  } catch (e) {
    db.close();
    fail('查询失败：' + e.message);
  }
  db.close();
  const truncated = rows.length > maxRows;
  if (truncated) rows = rows.slice(0, maxRows);
  const columns = rows.length ? Object.keys(rows[0]) : [];
  const clean = rows.map((r) => {
    const o = {};
    for (const k of Object.keys(r)) {
      let v = r[k];
      if (typeof v === 'bigint') v = Number(v);
      if (typeof v === 'string') v = truncate(v, 4000);
      o[k] = v;
    }
    return o;
  });
  emit({ columns, rows: clean, rowCount: clean.length, truncated });
}

// ---------- 入口 ----------

function main() {
  const specPath = process.argv[2];
  if (!specPath) return fail('缺少 spec 参数');
  let spec;
  try {
    spec = JSON.parse(fs.readFileSync(specPath, 'utf8'));
  } catch (e) {
    return fail('读取 spec 失败：' + e.message);
  }
  if (!spec || typeof spec !== 'object') return fail('spec 不合法');
  const dbPath = String(spec.dbPath || '');
  if (!dbPath) return fail('缺少 dbPath');
  spec.dbPath = dbPath;
  switch (String(spec.cmd || '')) {
    case 'index': return cmdIndex(spec);
    case 'stats': return cmdStats(spec);
    case 'search': return cmdSearch(spec);
    case 'read': return cmdRead(spec);
    case 'query': return cmdQuery(spec);
    default: return fail('未知命令：' + spec.cmd);
  }
}

try {
  main();
} catch (e) {
  fail(e && e.message ? e.message : String(e));
}
