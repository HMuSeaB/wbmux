# 存储清理改动总结（2026-12-01 → 2026-12-03）

> 一份按时间倒序的改动记录，覆盖 `internal/storage`、面板存储页、排除规则守护、
> 自动清理间隔，以及两个配套脚本。背景与设计原文在 `docs/HOUSEKEEPING.md`，
> 这里只讲**改了什么、为什么改、实测到什么数**。

---

## 一、起因

2026-12-01 一次实际清理暴露的问题：

| 现象 | 实测 |
|---|---|
| `~/.workbuddy` 总量 | 6.4GB |
| 单个会话 `modify_backup` | 2.1GB，其中 `.pdb`/`.exe` 构建产物副本 689MB |
| 单会话备份里的 `.jsonl`（对话正文副本） | 378MB / 1991 个文件 |
| 工作区下拉里的 0MB 空会话 | 279 个 → 清理后剩 41 个 |

根因不是"用户东西太多"，而是三件事叠加：

1. 客户端默认排除清单里有 `node_modules`、`.git`，**没有 `target/`、`obj/`、`*.pdb`**，
   构建一次就抄几十个 35MB 的 pdb 进备份；
2. 默认清单里有 `debug`/`statsig`/`plugins`/`binaries` 这些自留地，
   **漏了 `projects` 与 `workspace`** —— 客户端在备份自己的备份和对话正文；
3. 面板能删对话，但**没有任何入口看"到底什么在涨"**，只能手写 PowerShell。

---

## 二、改动时间线

| 日期 | 提交 | 内容 |
|---|---|---|
| 12-01 | `8824d54` | `tools/wb-cleanup.ps1`：缓存/空会话清理 + `-ExcludeBuildOutputs` |
| 12-01 | `647ab94` | `-PruneBuildArtifacts`：清掉已经写进备份的构建产物 |
| 12-01 | `34f7b89` | `tools/wb-export-conversations.py`：按工作区聚合导出 md |
| 12-02 | `6c4ef10` | **`internal/storage` + 面板存储页**（PR #17） |
| 12-02 | `42db7ea` | 文档收尾：脚本降级为"面板没开时的应急入口" |
| 12-02 | `9731e41` | 排除客户端自留目录 + 批量移回收站（PR #18） |
| 12-02 | `14a324c` | 排除规则守护：客户端重写后自动补回（PR #19） |
| 12-02 | `cfb982d` | 自动清理间隔可配，落盘持久化（PR #20） |

发版：v1.21.0（含 #18/#19）、v1.21.1。

---

## 三、`internal/storage`：一份实现，两个入口

原则是面板页和 AI Skill **都调 HTTP**，不各自解析磁盘。`internal/recyclenoise`
的教训就是"模式表抄两遍，很快漂"。

```
   AI（Skill）→ │  /api/storage   │ ← 面板「存储清理」页
                └────────┬────────┘
                         │ 同一套实现
                  internal/storage
                         │
        ┌────────────────┼────────────────┐
     Scan(只读)      PlanPrune/Execute   Add/RemoveBuildExcludes
```

与 `internal/sessions` 刻意分开：sessions 管"对话本身"（库行 + 正文 jsonl，
删除不可逆），storage 管"客户端自己的缓存"（删掉只是变慢或丢改前副本），
判据是文件年龄。混在一个包里会让"删除"这个动作的语义变模糊。

### 3.1 Scan（只读盘点）

- 类别：`backups`(modify_backup) / `logs` / `traces` / `clipboard` / `emptySessions`，
  顺序固定在 `KindOrder` 里，界面按这个顺序渲染。
- `prunable` 用**与 prune 完全相同的规则**计算，所以界面上显示的"可回收 N MB"
  就是实际会释放的量。
- **不出现**：`binaries`（删了要重下）、`plugins`（已装技能）、`blobs`
  （历史对话里的图片，删了对话残缺）。这三类根本不出现在报告里，
  免得有人在界面上顺手勾上。
- 默认阈值：备份/日志/追踪 14 天、空会话 7 天 / 200KB。

### 3.2 PlanPrune / Execute（移回收站，不是删除）

- 预演和执行**共用同一份 `Plan`**，避免"看的是一套、删的是另一套"。
- 删除一律走 `sessions.MoveToTrash`（`SHFileOperationW`），**从不 `os.Remove`**：
  备份是"改之前的副本"，删了没有第二次机会。
- 单个文件被占用只让这一条失败，不中断整批。
- 接口沿用 `sessions/clean` 的约定：**`dryRun=false` 且 `confirm=true` 才动手**。

### 3.3 批量化（`9731e41` 附带）

逐文件 `SHFileOperation` 在本机要 30–50ms，清 1.3 万个备份文件跑了十几分钟，
看起来像卡死。改成：

- `sessions.MoveToTrashMany`：一次调用传多字符串路径列表；
- `storage.ExecuteBatched`：每批 200，**批失败退化为逐条重试**，保证 `failed`
  仍能定位到具体文件；
- 目录不进批次（`SHFileOperation` 对目录处理不同，且只有几十个）。

改完后瓶颈变成"遍历 4 万个文件"本身，而不是移回收站的调用次数。

### 3.4 排除规则（`AddBuildExcludes` / `RemoveBuildExcludes`）

两组规则：

```go
// 通配规则：堵住新增
BuildExcludes = "**/target/**", "**/obj/**", "**/bin/Release/**",
                "**/*.pdb", "**/*.ilk", "**/*.lib", "**/*.dSYM/**", ...

// 客户端自留目录：按绝对路径，堵住"备份自己的备份"
ClientDataSubdirs = projects, workspace, logs, traces, blobs,
                    file-history, changes-detail, file-tree-manifests
```

几条设计约束：

- **只追加不删原有项**，撤销时只删"我们加的"；
- 用 `map[string]any` 读写 JSON，**保住客户端以后新增的字段**；
- 只改最近 30 天活跃的会话（老会话不会再跑构建，改它只是无意义的写）；
- 写回用紧凑 JSON，与客户端自身写法一致，避免整片 diff。

实测：23 个活跃会话补齐 212 条规则。

---

## 四、排除规则守护（`14a324c`）

PR #18 上线后很快发现**规则会消失**：客户端每次会话启动都用 bundle 里的
`getExcludedBackupRootsForInjection` 重写 `excluded_backup_roots.json`，
我们追加的规则被整份抹掉（重启后 `projects`、`workspace` 两条又没了）。

做法：

- 选择记在 `~/.workbuddy/wbmux-exclusions.json`（`ExclusionsEnabled` 标记）；
- 后台每 **90 秒**巡检一次活跃会话，缺了就补，**只在真补了东西时写日志**；
- 点「撤销」时**先清标记**，守护才不会在 90 秒后把用户的撤销顶回来——
  那比不做守护还糟；
- 面板上显示"守护是否在运行"，因为"规则写进去了"和"规则留住了"是两个问题。

真机验证：从在线会话里抹掉两条关键规则，**66 秒后自动补回**。

---

## 五、面板存储页（`6c4ef10`）

位置：「会话与数据」→ 存储清理（`assets/js/11-storage.js`）。

- **只在打开页面时扫描**：走 4 万个文件要一两秒，不能挂在 5 秒轮询上；
- 三段：缓存（每类一行 + 可回收量 + 清理按钮）、空会话、归档导出；
- 顶部开关「备份跳过构建产物」→ 调 `/api/storage/exclude`；
- prune 完成后用返回的增量更新数字，不重扫。

接口：

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/storage/audit` | 只读盘点 |
| GET/POST | `/api/storage/prune` | `{dryRun, confirm, targets, days, pruneBuildArtifacts}` |
| POST | `/api/storage/exclude` | `{action:"add"/"remove", confirm, activeDays}` |

---

## 六、自动清理间隔可配（`cfb982d`）

回收站噪声的自动清理原本写死 30 分钟。30 分钟对"整天开机"够用，
但对"临时盯一会儿"来说第一次清理永远不来，开关看起来像坏的。

- 界面下拉：5 / 10 / 15 / 30 分钟、1 / 3 / 6 / 12 小时；
- 落盘为 `autoCleanIntervalMin`，重启不会悄悄复位；
- **越界夹紧而不是报错**：`config.json` 是可以手改的，一个手滑的 `1`
  会让循环每分钟重扫整个回收站，`100000` 则"看着开着但永不触发"；
- 改间隔会**重启定时循环**，否则 ticker 会一直沿用旧周期直到下次启动；
- 默认仍是关闭，且只清"已识别的噪声"，绝不碰用户自己的文件。

---

## 七、两个配套脚本（现已降级为应急入口）

| 脚本 | 作用 | 现在的定位 |
|---|---|---|
| `tools/wb-cleanup.ps1` | 缓存/空会话清理、`-ExcludeBuildOutputs`、`-PruneBuildArtifacts` | **wbmux 没开着时**的兜底 |
| `tools/wb-export-conversations.py` | 按工作区聚合导出 md（index.md + `<project>.md`） | 面板导出是"每会话一个文件"，这个是聚合视图 |

注意：脚本和 `internal/storage` 各自维护一份模式表，改一边别忘了另一边
（`tools/README.md` 里写了这条约定）。

导出脚本的一个坑：注入的 `<system-reminder>` 块**不只在消息开头**，
工具结果之后还会出现，只处理前缀会把一半的提醒留在导出里——按区间删除才干净。

---

## 八、风险与护栏（仍然有效）

- **不做静默定时 prune**。定时任务只跑 audit 并在胶囊上给角标，清理必须人点。
- `pruneBuildArtifacts` 只按**后缀 + 路径段**匹配，不按类型猜——备份里混着源码副本；
  日志里逐类打印数量，事后能复核。
- `excluded_backup_roots.json` 归客户端所有，可能被覆写 → 守护补回 + 可撤销。
- macOS 数据目录不是 `~/.workbuddy`，audit 按 `variant.DataFolderName` 解析，不写死。
- 回收站不是垃圾桶：删到回收站 ≠ 空间回来了，回收站自己也会涨到几个 GB。
  清回收站时**先删 `$R` 并确认成功，再删 `$I`**，否则会留下资源管理器看不见的孤儿数据。

---

## 九、实测数据

| 项 | 数值 |
|---|---|
| 盘点总量（12-02） | 3.76GB（备份 2.67GB / 41575 文件、日志 1.00GB、追踪 85MB） |
| 勾选"构建产物"后可回收 | 582MB / 8125 个文件（预演不落盘） |
| 空会话清理 | 279 → 41 |
| 排除规则补齐 | 23 个活跃会话 / 212 条 |
| 守护补回耗时 | 66 秒（巡检周期 90 秒） |
| 回收站单轮清空 | 直接删除 13732 项 / 释放 1171MB（66 项被占用失败） |

---

## 十、已知遗留

- 面板「逐条删除会话」接口（`POST /api/sessions/clean/rows`）已实现，
  **界面仍未接按钮**，只能整组清理。
- 清回收站的主要耗时在 Defender 逐文件扫描，调用次数不是瓶颈；
  十万文件级别的 `$R` 目录仍是小时级。
- 双周审计自动化（只读，周六 09:00）会在每次运行时检查
  `excluded_backup_roots.json` 里 `projects`/`workspace` 两条是否还在，
  验证客户端有没有再次覆写——缺了只提醒，不自动补。
