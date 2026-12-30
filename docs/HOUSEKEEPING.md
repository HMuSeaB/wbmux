# 存储清理：把手工脚本收进面板与 Skill

> 起因：2026-12-01 一次实际清理——`~/.workbuddy` 6.4GB，其中单个会话的
> `modify_backup` 2.1GB（全是 `.pdb`/`.exe` 构建产物副本），工作区下拉里
> 还堆着 200+ 个 0MB 空会话。当时的做法是临时写 PowerShell 跑一遍，
> 现在要把它变成可重复、可被 AI 调用、也可在界面上点的东西。

## 一、现状盘点（别重复造）

面板「会话与数据」组里已经有：

| 已有能力 | 入口 | 覆盖什么 |
|---|---|---|
| 会话扫描 | `GET /api/sessions` | 按 `days`/`keep` 规则列出各项目会话，只读 |
| 整组清理 | `GET/POST /api/sessions/clean` | 预演 → 执行，**移入回收站**（可恢复） |
| 逐条删除 | `POST /api/sessions/clean/rows` | 删库行 + 对应 `<id>.jsonl`，不可逆，先删文件后删行。**接口已实现，界面未接按钮**（`sessions.html` 只调用了整组清理） |
| 导出 | `POST /api/sessions/export` | 每条会话一个 md |

也就是说「删某个对话」这件事**面板早就能做**，而且做得比我的脚本严谨
（回收站 + 两道确认 + 产物孤儿防护）。我不该另写一套。

`tools/wb-cleanup.ps1` 与 `tools/wb-export-conversations.py` 补的是面板**没有**的部分：

1. 缓存类：`modify_backup`、`logs`、`traces`、`clipboard-images`，以及空 `editor-sdk-*` 会话目录；
2. 备份的**排除规则**（`excluded_backup_roots.json` 里没有 `target/`、`*.pdb`，这是膨胀根因）；
3. 按**工作区聚合**的 md（面板是每条会话一个文件）。

### 2026-12-30 补充：会话中心「清理已勾选」与「交接提示词」

会话中心（`/sessions`）现在直接面向"会话太多导致启动卡顿"的场景：

| 能力 | 入口 | 说明 |
|---|---|---|
| 体量画像 + 自动勾选 | `GET /api/sessions` 的 `health` / `autoPick` 字段 | WB 会话扫 jsonl 算最大 `contextTokens`、图片张数/字节、行数、文件大小；`autoPick` = 候选（超期且超出保底）**或** 大上下文（≥300k）**或** 媒体多（≥8 张 / ≥5MB）**或** 正文 ≥10MB，且不在项目保底名次、不是 `working`、不是 24 小时内新建的 |
| 清理已勾选 | `POST /api/sessions/clean/pick` `{picks:[{id,vendor}], dryRun, confirm}` | 预演 → 确认；先备份 `workbuddy.db`，正文与同目录产物（`.file-rollback.ndjson`、`.meta.json`）移入回收站（勾选「永久删除」则不进回收站、两次确认后直接删除），再删库行（`session_usage_credit` / `session_turn_interruptions` / `session_model_switch_events` / `session_usage` / `sessions`）。**不可逆部分只有库行**，且建议先退出 WorkBuddy |
| 交接提示词 | `POST /api/sessions/handoff` `{id?, note?}` | 只读原会话：从 jsonl 提取用户诉求（`<user_query>`，过滤 system-reminder / task-notification）、最后助手结论、Write/Edit 改过的文件、是否中断在用户提问上，落盘 `~/.wbmux/handoffs/handoff_<id8>_<stamp>.md`，只返回几行短提示词；同一会话只保留最新一份（重新生成会清理旧文件，列表也按会话去重） |

配套修复：WorkBuddy 5.13+ 安装已不带 `better-sqlite3`（改用 Node 22 内置 `node:sqlite`），
`internal/migrate` 的 sqlite 运行时在找不到 better-sqlite3 时回退到 `require('node:sqlite').DatabaseSync`
（脚本 `sqlite.js` 补了 `db.transaction` 包装），否则 5.13.2 上会话中心一个 WB 会话都读不出来。

## 二、目标形态

```
                ┌──────────────┐
   AI（Skill）→ │  /api/storage │ ← 面板「存储清理」页
                └──────┬───────┘
                       │ 同一套实现
                internal/storage
                       │
      ┌────────────────┼────────────────┐
   audit(只读)      prune(移回收站)    exclude(写规则)
```

原则：**一份实现，两个入口**。Skill 与界面都调 HTTP，不各自解析磁盘——
`tools/README.md` 里 recycle-noise 的教训就是"模式表抄两遍，很快漂"。

## 三、接口设计

| 方法 | 路径 | 语义 |
|---|---|---|
| GET | `/api/storage/audit` | 只读。返回各类占用：`backups`(modify_backup)/`logs`/`traces`/`clipboard`/`emptySessions`，每项含 `bytes`、`files`、`prunable`(按阈值算的可回收量)、`buildArtifacts` |
| POST | `/api/storage/prune` | 执行。体：`{dryRun, confirm, targets:["backups","logs","traces"], days, pruneBuildArtifacts}`；不传 `confirm` 只回计划 |
| POST | `/api/storage/exclude` | 把产物规则追加进活跃会话的 `excluded_backup_roots.json`，返回加了几条、影响几个会话 |

沿用 `sessions/clean` 的约定：**`dryRun=false` 且 `confirm=true` 才动手**；
删除一律走 `internal/sessions/trash_windows.go`（`SHFileOperationW`），不进
`os.Remove` —— 备份是"改前副本"，删了没有第二次机会。

## 四、面板页

挂在「会话与数据」组下，新页 `storage`，三段：

1. **缓存**：一行一类（备份 / 日志 / 追踪 / 剪贴板），右侧「可回收 N MB」+ 清理按钮；
   顶部一个开关「备份跳过构建产物」（写 exclude）。
2. **空会话**：0MB 且 N 天未动的 `editor-sdk-*` / 空壳会话，一键移回收站。
3. **归档**：一个按钮调 `/api/sessions/export`，导出到 `Documents/wb-sessions`。

页面首次打开才扫（扫描 2.8 万文件约 20 秒，不能跟着 5 秒轮询跑）；
prune 完成后用返回的增量更新数字，不重扫。

## 五、Skill

`~/.workbuddy/skills/wb-housekeeping/SKILL.md`，触发词：占空间、磁盘、清理、
工作区太多、备份太大、删对话、归档对话。

固定流程（写进 SKILL.md，让 AI 不走样）：

1. 先 `GET /api/storage/audit`，把结果排成表给用户看；
2. 只列**可回收**项，不擅自扩大范围；
3. 用户点头后 `POST /api/storage/prune`，带上用户选的目标；
4. 涉及删会话时，改用面板已有的 `/api/sessions/clean/rows`，并要求用户逐条确认；
5. 全程不碰 `binaries/`、`plugins/`、`blobs/`——前两个删了要重下，
   `blobs` 是历史对话里的图片，删了对话就残。

## 六、实现顺序与工作量

| 步 | 内容 | 估算 | 状态 |
|---|---|---|---|
| 1 | `internal/storage`：audit（`filepath.WalkDir`，跨平台）+ 单元测试 | 2–3h | ✅ PR #17 |
| 2 | prune：按类型 + 天数，复用回收站实现 | 2–3h | ✅ PR #17 |
| 3 | exclude：写 `excluded_backup_roots.json`，可撤销（记录我们加的规则） | 1h | ✅ PR #17 |
| 4 | 面板页 + 导航项 | 3–4h | ✅ PR #17 |
| 5 | Skill 包装（含 SKILL.md 与触发词） | 1h | ✅ `~/.workbuddy/skills/wb-cache-cleanup` |
| 6 | `wb-cleanup.ps1` 退化为"面板没开着时的应急入口" | 0.5h | ⏳ 待改 README |

实测（2026-12-02，本机）：盘点 3.76GB（备份 2.67GB / 日志 1.00GB / 追踪 85MB），
勾选"构建产物"后可回收 582MB / 8125 个文件；预演不落盘。

## 七、风险与护栏

- **不做静默定时清理**。定时任务只跑 audit 并在胶囊上给个角标，prune 必须人点。
- 备份目录里可能混着源码副本（不只产物），所以 `pruneBuildArtifacts` 只按
  **后缀 + 路径段**匹配，且日志里逐类打印数量，事后能复核。
- `excluded_backup_roots.json` 归客户端所有，可能被覆写。做法：只追加、
  不删除原有项；面板上显示"我们加了哪几条"，便于发现问题时回退。
- macOS 的客户端数据目录不是 `~/.workbuddy`（另有 `Application Support`），
  audit 要按 `variant.DataFolderName` 解析，别写死。

## 三、命令审计日志（logs/sandbox）单列一类

2026-12-14 补：`logs/sandbox/<YYYYMMDD>/sandbox_center_<pid>_<seq>.log` 是后台沙箱中心
**逐条命令**的审计日志（每行一个 `decide_command`，带完整 argv 与路径）。它有三个
与"运行日志"不同的性质，所以不能再挂在 `logs` 那一类下面：

1. **单文件没有上限**：实测单文件可到 74 MB；重的一天（12-13）写了 142 MB。
   `logs` 的判据是"单文件 mtime 够老"，而这一类的 mtime 永远是当天，
   于是"昨天写了 142 MB"在 14 天判据下显示"可回收 0 B"，用户看不懂也清不掉。
2. **按天目录组织**：整目录回收比逐文件快得多（一天几百个文件），
   判据也就该是"这一天离今天多远"，而不是文件年龄。
3. **今天那一天永远不能动**：沙箱中心正持有句柄并往里写。

因此新增 `KindSandboxLogs`（面板里叫「沙箱审计日志」），保留期固定 **7 天**
（与客户端自身的滚动一致——实测 20261207 目录在 12-14 已自行消失），
**默认永久删除、不进回收站**：它们是审计痕迹、恢复价值为零，进回收站会在 C 盘
再占一份同样体积（实测有用户因此把回收站堆到 8 GB）。

| 入口 | 说明 |
|---|---|
| 面板「存储清理」页 | 新增一段按天表格 + 「清理到期的天目录」，先预演再确认 |
| `GET /api/storage/sandbox` | 只读盘点（`?retainDays=7`） |
| `POST /api/storage/sandbox/prune` | `{dryRun,confirm,retainDays,trash}`；`trash:true` 才进回收站 |
| `wbmux storage sandbox` | 命令行：默认预演，`--yes` 执行，`--retain` 改保留天数，`--trash` 改进回收站 |

`logs` 类在 Scan/PlanPrune 里都显式跳过 `sandbox` 子目录：否则同一批文件会被
两个类别各算一遍（总量翻倍），且"清全部"时会把今天正在写的日志一起带走。
