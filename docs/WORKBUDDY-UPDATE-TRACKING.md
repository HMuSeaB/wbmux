# WorkBuddy 版本跟进与写盘回归计划

> 状态：**暂停在「观察」阶段**（2026-12-14）。用户决定新版本可以慢一点，先把计划与基线写下来。
> 关联：wbmux `450e811`（面板解包对比）、`4dfea00`（沙箱日志清理）、`internal/asarx`、
> 以及 zerogravity-src 的写盘守护卡（io-guard，`892df0d`）。

## 1. 现状（已核实的事实，不是推测）

| 项 | 值 |
|---|---|
| 已安装 | 壳 `37.10.3-42` / appVersion `5.8.3`（2026-10-15 构建） |
| 已下载解包 | 壳 `37.10.3-43` / `5.9.3`（2026-10-27 构建），SHA256 与 winget 清单一致 |
| 渠道上更新的 | Store 通道 `5.11.3`；国际版 `5.9.4` |
| 5.8.3 → 5.9.3 的关键差异 | 沙箱内核 `5.8.6 → 5.9.5`；新增 `@genie/agent-harness`（43.9 MB）；移除 `openai` / `@openai/agents-core` / `@opentelemetry/otlp-*`；asar 96.5 → 182 MB |
| 安装包留存 | `D:/4rchive/_wbpkg/WorkBuddy-5.9.3.exe`（430 MB）。解包目录（1.6 GB）已删除，随时可用面板重解 |

已知的写盘基线（本机实测，2026-12-14）：

- `logs/sandbox/<YYYYMMDD>/sandbox_center_*.log`：单文件无上限（实测 74 MB / 20.5 MB 仍在长），
  重的一天 142 MB；客户端自己只滚动 7 天。
- Antigravity 侧 `agyhub_summaries_proto.pb`：任务活跃期 125 KB × 5–7 次/分。
- 中控 `safety_monitor_state.json`：省写模式下 ≤1 次/分钟（官方默认 10 s）。

## 2. 决定：先不升级

理由：

1. 5.9.3 / 5.11.3 的**写盘行为未知**，解包只能看到版本号与代码组成，看不到运行时频率；
2. 升级会覆盖客户端安装目录，且当前开着「防强制更新物理锁」，需要先手动关掉才能升；
3. 当前写盘已经被两层手段压住（io-guard 省写模式 + `wbmux storage sandbox` 清理），
   没有「不升就出事」的压力。

## 3. 待办（按节奏，不限期）

### Phase 1 · 补全版本链（约 5 分钟，随时可做）

- [ ] 下载 Store 通道 `5.11.3`（msix 容器，`winget download` 或直链），用面板「解包并对比」跑一次
- [ ] 重点看两处：沙箱内核版本目录、`cli/` 下新包；确认 5.9.5 之后有没有再进一版
- [ ] 把结论补进本文档的差异表

### Phase 2 · 升级窗口（需要 15–30 分钟不被打断）

- [ ] 备份：`%APPDATA%\WorkBuddy`（用户数据）+ 记录当前 `version` 与 asar 摘要
- [ ] 面板关闭「防强制更新物理锁」（否则升级会被自己拦住）
- [ ] 安装 `5.9.3`（或届时最新的稳定版），启动一次，确认能登录、会话在
- [ ] 升级后立刻做写盘回归（见 §4），采样 30 分钟

### Phase 3 · 判定（升级后当天）

- [ ] 若沙箱日志的「天增量」明显低于 142 MB 量级 → 说明官方改了，考虑把面板「写盘守护」保留在省写，观察一周
- [ ] 若 Antigravity `pb` 重写频率降到 1 次/分以下 → 在 io-guard 卡上点「一键恢复官方写入」，退出省写
- [ ] 若两者都没变 → 保持省写，`storage sandbox --retain 7` 维持现状

### Phase 4 · 清理策略复盘（一周后）

- [ ] 看 `logs/sandbox` 的自然增长（客户端 7 天滚动 + 我们的面板清理是否重复）
- [ ] 若面板清理实际很少触发 → 说明客户端滚动够用，把面板那一类降级为「只读展示」
- [ ] 若仍频繁触发 → 考虑把保留期从 7 天调到 3 天（面板 `retainDays` 参数已支持）

## 4. 验收命令

```bash
# 写盘行为（Antigravity 侧）
curl -s -X POST http://127.0.0.1:9527/api/io-guard/probe | jq '.upstream, .verdict'

# 沙箱日志（WorkBuddy 侧）：先预演，确认天目录清单
wbmux storage sandbox --retain 7
# 确认后再执行
wbmux storage sandbox --retain 7 --yes

# 版本对比（面板同源接口）
curl -s "http://127.0.0.1:<port>/api/update/inspect?dir=D:/4rchive/_wbpkg&t=<token>"
```

面板入口：「双开与启动」页 →「安装包解包与版本对比」；「存储清理」页 →「命令审计日志」。

## 5. 风险与回滚

| 风险 | 处置 |
|---|---|
| 升级后登录态丢失 | 升级前备份 `%APPDATA%\WorkBuddy`；wbmux 的「切回 pro 主号」可快速恢复快照 |
| 升级后写盘更凶 | 沙箱日志用 `wbmux storage sandbox --yes` 随时清；io-guard 已是 throttle |
| 升级破坏本地配置（模型注入、排除规则） | 面板「自定义模型 / 存储清理 → 排除规则守护」会按需补回 |
| 想退回旧版 | `D:/4rchive/_wbpkg/WorkBuddy-5.9.3.exe` 是向前；回退需要旧版包，**目前没有留存 5.8.3 安装包**——若要回退能力，升级前先 `winget download` 一份 5.8.3 |

> 最后一条要在 Phase 2 之前补做：先留 5.8.3 的安装包，再升级。否则回退只能靠重装最新版。
