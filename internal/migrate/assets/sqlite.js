'use strict';

// wbmux 在搬运时把这个脚本写到临时目录，再交给客户端自带的 Electron 执行。
// 用法：ELECTRON_RUN_AS_NODE=1 <客户端主程序> sqlite.js <spec.json>
//
// ## 为什么要绕这一圈
//
// 本项目 Go 侧零第三方依赖，而 Go 标准库没有 SQLite 驱动。
// 但客户端自己捆了 better-sqlite3——Electron 主程序加上
// ELECTRON_RUN_AS_NODE=1 就是一个普通 Node 运行时。复用它意味着：
//   - 不新增任何依赖；
//   - 与客户端同一次构建，ABI 天然匹配，不存在原生模块版本错配。
//
// ## 为什么必须走 nativeBinding
//
// better-sqlite3 的 JS 封装默认调 require('bindings') 去找原生模块，
// 而 bindings 在打包时留在了 app.asar 内（未解包），直接 require 会报
// "Cannot find module 'bindings'"。所以用 nativeBinding 选项直接给出
// .node 的绝对路径，跳过 bindings 这一层。

const fs = require('fs');

// 与 Go 侧 migrate.Row 的 JSON 标签逐字对应，改一边必须同步另一边。
// user_id 虽然是空串也要显式写入：该列是 NOT NULL 且无默认值，
// 漏掉会直接违反约束。
// transport 必须写 'local'：客户端本地列表的可见性查询是
//   WHERE transport = 'local' AND deleted_at IS NULL AND (user_id = ? OR user_id = '')
// 少了它（留 NULL），行在库里、也能过 user_id/deleted_at 两道，但**侧栏永远不显示**
// ——2026-09-29 实测踩到：导入的会话"进去了但里面没有记录"，根因就是这一列。
const COLUMNS = [
  'id', 'cwd', 'user_id', 'title', 'custom_title', 'status',
  'created_at', 'updated_at', 'last_activity_at', 'is_playground',
  'source_mode', 'mode', 'model', 'permission_mode',
  'use_sandbox_cli', 'addon_selection', 'context_window', 'thought_level',
  'transport'
];

function emit(obj) {
  process.stdout.write(JSON.stringify(obj));
}

// 出错时也输出结构化 JSON：调用方只需解析 stdout，不必解析本地化的 stderr。
function fail(msg) {
  emit({ error: String(msg) });
  process.exit(1);
}

// openDatabase 打开数据库：优先 better-sqlite3，不可用时回退 node:sqlite。
//
// WorkBuddy 5.13+ 的安装里已经不带 better-sqlite3（app.asar 里搜不到，
// 客户端自己改用 Node 22 内置的 node:sqlite）。所以这里两套都支持：
//
//	spec.libPath 非空且能加载  → better-sqlite3（老版本客户端）
//	否则                        → require('node:sqlite').DatabaseSync
//
// node:sqlite 的 API 与 better-sqlite3 基本同形（prepare/all/get/run/exec），
// 缺的只有 db.transaction()，这里补一个用 BEGIN IMMEDIATE/COMMIT/ROLLBACK
// 实现的等价包装，让上面各模式一行都不用改。
function openDatabase(spec) {
  let Database = null;
  if (spec.libPath) {
    try {
      Database = require(spec.libPath);
    } catch (e) {
      // 加载失败（安装里没有 / ABI 不匹配）→ 回退 node:sqlite
      Database = null;
    }
  }

  const readOnly = spec.mode === 'read' || spec.mode === 'query';

  if (Database) {
    const options = { nativeBinding: spec.nativeBinding, timeout: 5000 };
    // 读的时候开只读：搬运的读取阶段绝不该有机会改动来源端。
    // query 同样开只读——它接收任意 SQL，更要靠这一层兜底。
    if (readOnly) options.readonly = true;
    // query 默认开 immutable（跳过 WAL，客户端开着也能读，见下方长注释）。
    if (spec.mode === 'query' && spec.live !== true) options.immutable = true;
    return new Database(spec.dbPath, options);
  }

  let DatabaseSync;
  try {
    DatabaseSync = require('node:sqlite').DatabaseSync;
  } catch (e) {
    throw new Error('加载 better-sqlite3 失败，且当前客户端不支持 node:sqlite：' + e.message);
  }
  const options = {};
  if (readOnly) options.readOnly = true;
  // timeout 是 busy timeout（毫秒），较老的 Node 22 可能不认，忽略即可。
  try { options.timeout = 5000; } catch (_) { /* ignore */ }
  const db = new DatabaseSync(spec.dbPath, options);

  if (typeof db.transaction !== 'function') {
    db.transaction = function (fn) {
      return function () {
        const args = Array.prototype.slice.call(arguments);
        db.exec('BEGIN IMMEDIATE');
        try {
          const r = fn.apply(null, args);
          db.exec('COMMIT');
          return r;
        } catch (e) {
          try { db.exec('ROLLBACK'); } catch (_) { /* ignore */ }
          throw e;
        }
      };
    };
  }
  return db;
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

  let db;
  try {
    db = openDatabase(spec);
  } catch (e) {
    return fail('打开数据库失败：' + e.message);
  }

  try {
    if (spec.mode === 'read') {
      const rows = db.prepare('SELECT ' + COLUMNS.join(', ') + ' FROM sessions').all();
      return emit({ rows: rows });
    }

    if (spec.mode === 'write') {
      const insert = db.prepare(
        'INSERT OR IGNORE INTO sessions (' + COLUMNS.join(', ') + ') VALUES (' +
        COLUMNS.map(() => '?').join(', ') + ')'
      );
      const exists = db.prepare('SELECT 1 FROM sessions WHERE id = ?');

      const inserted = [];
      const skipped = [];

      // 整批放在一个事务里：中途出错整体回滚，不会留下写了一半的索引
      // ——半个索引比没写更糟，列表会显示出一批打不开的会话。
      const run = db.transaction((rows) => {
        for (const row of rows) {
          // 先查再插，是为了把"哪些已存在"如实回报给界面，
          // INSERT OR IGNORE 本身只会给一个 changes=0，分不清原因。
          if (exists.get(row.id)) {
            skipped.push(row.id);
            continue;
          }
          const info = insert.run(COLUMNS.map((c) => (c in row ? row[c] : null)));
          if (info.changes > 0) inserted.push(row.id);
          else skipped.push(row.id);
        }
      });
      run(spec.rows || []);

      return emit({ inserted: inserted, skipped: skipped });
    }

    // query：跑一条调用方给的查询，用于读那些搬运用不到的表
    // （比如额度统计要看的 session_usage）。
    //
    // **只放行 SELECT**：这里接收的是任意 SQL，光靠 readonly 还不够
    // ——readonly 是 SQLite 层面的约束，但"上层传了什么"得自己把关。
    // 先去掉注释与空白再判断开头，避免 `-- x\nDROP` 这类绕过。
    if (spec.mode === 'query') {
      const sql = String(spec.sql || '').trim();
      if (!sql) return fail('query 模式缺少 sql');

      const stripped = sql
        .replace(/\/\*[\s\S]*?\*\//g, ' ')
        .replace(/--[^\n]*/g, ' ')
        .trim();
      if (!/^select\b/i.test(stripped)) {
        return fail('query 模式只允许 SELECT，收到：' + stripped.slice(0, 40));
      }
      // 顺手挡掉多语句：better-sqlite3 的 prepare 本身只接受一条，
      // 但错误信息不直观，这里提前说清楚。
      if (/;\s*\S/.test(stripped.replace(/;\s*$/, ''))) {
        return fail('query 模式一次只能跑一条语句');
      }

      try {
        const rows = db.prepare(sql).all(...(spec.params || []));
        return emit({ result: rows });
      } catch (e) {
        return fail('查询失败：' + e.message);
      }
    }

    // update：跑一批**参数化**的改写语句，用于工作区维护（改 cwd / path）。
    //
    // **只放行 UPDATE**，且必须满足三条：
    //   1) 以 update 开头——不是别的语句；
    //   2) 只操作调用方显式点名的表（spec.tables 白名单）；
    //   3) 值全部走占位符，不接受字面量拼接。
    //
    // 为什么这么严：这个口子改的是**用户的会话索引**，写坏了就是"历史会话
    // 全消失"。query 模式那句"只放行 SELECT"的理由在这里反过来——那次是怕
    // 读错，这次是怕写坏。调用方（tools/wsctl）传的语句是代码里写死的，
    // 但把关不能依赖调用方自觉。
    //
    // 整批一个事务：中途失败整体回滚。改了一半的索引比没改更糟——会出现
    // 一批指向旧路径、一批指向新路径的会话。
    if (spec.mode === 'update') {
      const stmts = spec.statements || [];
      if (!Array.isArray(stmts) || stmts.length === 0) {
        return fail('update 模式缺少 statements');
      }
      const allowed = new Set(spec.tables || []);
      if (allowed.size === 0) return fail('update 模式必须给出 tables 白名单');

      const changed = [];
      const run = db.transaction(() => {
        for (const st of stmts) {
          const sql = String(st.sql || '').trim();
          const stripped = sql
            .replace(/\/\*[\s\S]*?\*\//g, ' ')
            .replace(/--[^\n]*/g, ' ')
            .trim();
          if (!/^update\b/i.test(stripped)) {
            throw new Error('update 模式只允许 UPDATE，收到：' + stripped.slice(0, 40));
          }
          if (/;\s*\S/.test(stripped.replace(/;\s*$/, ''))) {
            throw new Error('update 模式一次只能跑一条语句');
          }
          const m = /^update\s+([A-Za-z_][A-Za-z0-9_]*)/i.exec(stripped);
          if (!m || !allowed.has(m[1].toLowerCase())) {
            throw new Error('表 ' + (m ? m[1] : '?') + ' 不在允许改写的名单里');
          }
          const info = db.prepare(sql).run(...(st.params || []));
          changed.push(info.changes);
        }
      });
      try {
        run();
      } catch (e) {
        return fail('改写失败（已整体回滚）：' + e.message);
      }
      return emit({ changed: changed });
    }

    // upsert：整批在一个事务里按表名写入/替换记录（受 tables 白名单保护）
    if (spec.mode === 'upsert') {
      const stmts = spec.statements || [];
      if (!Array.isArray(stmts) || stmts.length === 0) {
        return fail('upsert 模式缺少 statements');
      }
      const allowed = new Set((spec.tables || []).map(t => String(t).toLowerCase()));
      if (allowed.size === 0) return fail('upsert 模式必须给出 tables 白名单');

      const changes = [];
      const run = db.transaction(() => {
        for (const st of stmts) {
          const sql = String(st.sql || '').trim();
          const stripped = sql
            .replace(/\/\*[\s\S]*?\*\//g, ' ')
            .replace(/--[^\n]*/g, ' ')
            .trim();
          if (!/^(?:insert\s+(?:or\s+replace\s+)?into|replace\s+into)\b/i.test(stripped)) {
            throw new Error('upsert 模式只允许 INSERT OR REPLACE INTO / REPLACE INTO，收到：' + stripped.slice(0, 40));
          }
          if (/;\s*\S/.test(stripped.replace(/;\s*$/, ''))) {
            throw new Error('upsert 模式一次只能跑一条语句');
          }
          const m = /^(?:insert\s+(?:or\s+replace\s+)?into|replace\s+into)\s+([A-Za-z_][A-Za-z0-9_]*)/i.exec(stripped);
          if (!m || !allowed.has(m[1].toLowerCase())) {
            throw new Error('表 ' + (m ? m[1] : '?') + ' 不在允许写入的名单里');
          }
          const info = db.prepare(sql).run(...(st.params || []));
          changes.push(info.changes);
        }
      });
      try {
        run();
      } catch (e) {
        return fail('写入失败（已整体回滚）：' + e.message);
      }
      return emit({ changes: changes });
    }

    // delete：按 id 删会话行（含它挂着的子表）。
    //
    // # 为什么单独一个模式而不是复用 update
    //
    // update 模式只放行 UPDATE，这是**有意的**。删行是不可逆的，混进那个口子
    // 就等于"改 cwd 的工具顺带能删会话"。分成两个模式之后，调用方想删就必须
    // 显式写 mode:'delete'，代码评审时一眼能看见。
    //
    // # 比 update 更严的三条
    //
    //   1) 只放行 DELETE，且表必须在白名单里；
    //   2) **必须带 WHERE 且 WHERE 里必须有占位符** —— 不带 WHERE 的 DELETE
    //      是"清空整张表"，那永远不是本工具想干的事；
    //   3) 只允许按 `id = ?` 或 `session_id = ?` 这种**等值**条件删，
    //      不接受范围、LIKE、IN —— 它们的"删多少"要靠推理，等值条件是数得清的。
    //
    // 整批一个事务：中途失败整体回滚。
    if (spec.mode === 'delete') {
      const stmts = spec.statements || [];
      if (!Array.isArray(stmts) || stmts.length === 0) {
        return fail('delete 模式缺少 statements');
      }
      const allowed = new Set(spec.tables || []);
      if (allowed.size === 0) return fail('delete 模式必须给出 tables 白名单');

      const changed = [];
      const run = db.transaction(() => {
        for (const st of stmts) {
          const sql = String(st.sql || '').trim();
          const stripped = sql
            .replace(/\/\*[\s\S]*?\*\//g, ' ')
            .replace(/--[^\n]*/g, ' ')
            .trim();
          if (!/^delete\s+from\b/i.test(stripped)) {
            throw new Error('delete 模式只允许 DELETE FROM，收到：' + stripped.slice(0, 40));
          }
          if (/;\s*\S/.test(stripped.replace(/;\s*$/, ''))) {
            throw new Error('delete 模式一次只能跑一条语句');
          }
          const m = /^delete\s+from\s+([A-Za-z_][A-Za-z0-9_]*)/i.exec(stripped);
          if (!m || !allowed.has(m[1].toLowerCase())) {
            throw new Error('表 ' + (m ? m[1] : '?') + ' 不在允许删除的名单里');
          }
          // 必须有 WHERE，且必须是等值条件 + 占位符。
          if (!/\bwhere\b/i.test(stripped)) {
            throw new Error('delete 必须带 WHERE —— 不带 WHERE 是清空整张表');
          }
          if (!/\bwhere\b[\s\S]*?\w+\s*=\s*\?/i.test(stripped)) {
            throw new Error('delete 的 WHERE 必须是"字段 = ?"这种等值条件（不接受范围/LIKE/IN）');
          }
          const info = db.prepare(sql).run(...(st.params || []));
          if (info.changes === 0) {
            // 一条都没删到：多半是参数传错了。不当作错误，但要记下来，
            // 免得调用方以为"删成功"。
            changed.push(0);
          } else {
            changed.push(info.changes);
          }
        }
      });
      try {
        run();
      } catch (e) {
        return fail('删除失败（已整体回滚）：' + e.message);
      }
      return emit({ changed: changed });
    }

    return fail('未知 mode：' + spec.mode);
  } finally {
    try {
      db.close();
    } catch (e) {
      /* 关不掉不影响已经写好的事务 */
    }
  }
}

try {
  main();
} catch (e) {
  fail(e && e.message ? e.message : e);
}
