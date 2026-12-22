'use strict';

// wbmux 数据导入：把一批行写进 SQLite（建表 / 补列 / 去重插入），并记录元数据。
// 用法：ELECTRON_RUN_AS_NODE=1 <客户端主程序> import.js <spec.json>
//
// 与 internal/migrate/assets/sqlite.js 同一套思路：Go 侧零第三方依赖，借客户端
// 自带的 Electron 当 Node 运行时 + 客户端捆绑的 better-sqlite3（走 nativeBinding
// 直达 .node，绕过打包在 asar 里的 bindings）。

const fs = require('fs');

function emit(obj) {
  process.stdout.write(JSON.stringify(obj));
}

function fail(msg) {
  emit({ error: String(msg) });
  process.exit(1);
}

// 双引号包住标识符，内部双引号翻倍——SQLite 的标准转义方式。
function q(name) {
  return '"' + String(name).replace(/"/g, '""') + '"';
}

function main() {
  const specPath = process.argv[2];
  if (!specPath) return fail('缺少 spec 参数');
  let spec;
  try {
    spec = JSON.parse(fs.readFileSync(specPath, 'utf8'));
  } catch (e) {
    return fail('读取 spec 失败：' + e.message);
  }

  const table = String(spec.table || '');
  const cols = Array.isArray(spec.columns) ? spec.columns.map(String) : [];
  const rows = Array.isArray(spec.rows) ? spec.rows : [];
  const keys = Array.isArray(spec.keys) ? spec.keys : [];
  if (!table) return fail('缺少目标表名');
  if (!cols.length) return fail('没有可导入的列');
  if (keys.length !== rows.length) return fail('内部错误：行键数量与行数不一致');

  let Database;
  try {
    Database = require(spec.libPath);
  } catch (e) {
    return fail('加载 better-sqlite3 失败：' + e.message);
  }

  let db;
  try {
    db = new Database(String(spec.dbPath), { nativeBinding: spec.nativeBinding, timeout: 5000 });
  } catch (e) {
    return fail('打开数据库失败：' + e.message);
  }

  try {
    try { db.pragma('busy_timeout = 5000'); } catch (_) {}

    db.exec(
      'CREATE TABLE IF NOT EXISTS "_wbmux_dataimports" (' +
        'job_id TEXT PRIMARY KEY, name TEXT, source TEXT, sheet TEXT, table_name TEXT, ' +
        'key_columns TEXT, headers TEXT, last_run_at TEXT, status TEXT, error TEXT, ' +
        'seen INTEGER, inserted INTEGER, skipped INTEGER, ' +
        'added_columns TEXT, missing_columns TEXT)'
    );

    const metaStmt = db.prepare(
      'INSERT INTO "_wbmux_dataimports" (job_id, name, source, sheet, table_name, key_columns, headers, ' +
        'last_run_at, status, error, seen, inserted, skipped, added_columns, missing_columns) ' +
        'VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ' +
        'ON CONFLICT(job_id) DO UPDATE SET name=excluded.name, source=excluded.source, sheet=excluded.sheet, ' +
        'table_name=excluded.table_name, key_columns=excluded.key_columns, headers=excluded.headers, ' +
        'last_run_at=excluded.last_run_at, status=excluded.status, error=excluded.error, seen=excluded.seen, ' +
        'inserted=excluded.inserted, skipped=excluded.skipped, added_columns=excluded.added_columns, ' +
        'missing_columns=excluded.missing_columns'
    );
    const now = new Date().toISOString();
    const job = spec.job || {};

    function record(status, errMsg, seen, inserted, skipped, added, missing) {
      try {
        metaStmt.run(
          String(job.id || ''),
          String(job.name || ''),
          String(spec.source || ''),
          String(spec.sheet || ''),
          table,
          JSON.stringify(Array.isArray(spec.keyColumns) ? spec.keyColumns : []),
          JSON.stringify(cols),
          now,
          status,
          String(errMsg || ''),
          seen || 0,
          inserted || 0,
          skipped || 0,
          JSON.stringify(added || []),
          JSON.stringify(missing || [])
        );
      } catch (_) {
        // 记录元数据失败不应盖住真正的导入错误。
      }
    }

    let created = false;
    let addedColumns = [];
    let missingColumns = [];

    const run = db.transaction(() => {
      const exists = db
        .prepare("SELECT name FROM sqlite_master WHERE type='table' AND name=?")
        .get(table);

      if (!exists) {
        const defs = cols.map(q).concat([
          '"_wbmux_row_key" TEXT PRIMARY KEY',
          '"_wbmux_imported_at" TEXT NOT NULL',
        ]);
        db.exec('CREATE TABLE ' + q(table) + ' (' + defs.join(', ') + ')');
        created = true;
      } else {
        const info = db.prepare('PRAGMA table_info(' + q(table) + ')').all();
        const have = new Map(info.map((r) => [String(r.name).toLowerCase(), String(r.name)]));

        for (const c of cols) {
          if (!have.has(c.toLowerCase())) {
            db.exec('ALTER TABLE ' + q(table) + ' ADD COLUMN ' + q(c));
            have.set(c.toLowerCase(), c);
            addedColumns.push(c);
          }
        }
        const want = new Set(cols.map((c) => c.toLowerCase()));
        for (const r of info) {
          const n = String(r.name);
          const low = n.toLowerCase();
          if (low.indexOf('_wbmux_') === 0) continue;
          if (!want.has(low)) missingColumns.push(n);
        }
      }

      const targetCols = cols.map(q).concat(['"_wbmux_row_key"', '"_wbmux_imported_at"']);
      const placeholders = new Array(cols.length + 2).fill('?').join(', ');
      const insert = db.prepare(
        'INSERT OR IGNORE INTO ' + q(table) + ' (' + targetCols.join(', ') + ') VALUES (' + placeholders + ')'
      );
      let inserted = 0;
      for (let i = 0; i < rows.length; i++) {
        const r = Array.isArray(rows[i]) ? rows[i] : [];
        const params = [];
        for (let c = 0; c < cols.length; c++) {
          let v = c < r.length ? r[c] : null;
          if (v === undefined) v = null;
          // better-sqlite3 不接受布尔值绑定，转成 0/1 整数。
          if (typeof v === 'boolean') v = v ? 1 : 0;
          params.push(v);
        }
        params.push(String(keys[i]));
        params.push(now);
        const info = insert.run(...params);
        if (info.changes > 0) inserted++;
      }
      return inserted;
    });

    let inserted;
    try {
      inserted = run();
    } catch (e) {
      record('error', e.message, rows.length, 0, 0, addedColumns, missingColumns);
      return fail('导入失败（已整体回滚）：' + e.message);
    }

    const skipped = rows.length - inserted;
    record('ok', '', rows.length, inserted, skipped, addedColumns, missingColumns);
    emit({
      created: created,
      seen: rows.length,
      inserted: inserted,
      skipped: skipped,
      addedColumns: addedColumns,
      missingColumns: missingColumns,
    });
  } finally {
    try { db.close(); } catch (_) {}
  }
}

try {
  main();
} catch (e) {
  fail(e && e.message ? e.message : e);
}
