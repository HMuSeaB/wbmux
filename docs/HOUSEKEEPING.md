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
