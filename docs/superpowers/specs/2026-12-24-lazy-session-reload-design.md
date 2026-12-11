# 懒重载与卡死修复批设计（2026-12-24）

> 背景：设置→模型保存（models.upsert / config.save_all）报错的模型时，界面卡死、后台 RPC 无响应、Ctrl+C 无法退出；仅在发过聊天请求后复现。排查结论见会话记录与 memory `web-models-upsert-hang-investigation.md`。

## 1. 根因（三处结构性偏差叠加）

1. **急切重载偏差**：Python 无 target 时走 `_mark_session_adapters_stale_for_reload`（标脏，请求边界懒重载，interface_deep.py:13492-13502）；Go 侧原实现为立即逐个重载所有 live child（旧注释自认偏差）。models.upsert → `ReloadAgentsConfig` fan-out → child 重载（MCP 注册/刷新、技能 rail 刷新，无超时）→ 卡住。发过聊天才有 live agent/child，故仅在此时复现。
2. **WS 读循环串行**：Python handler 是 asyncio 协程，await 处交出事件循环；Go 读循环单 goroutine 内联执行 handler，一条慢 RPC 阻塞整个连接。
3. **转发无超时**：`configForwardToAgent` 等三处 `SendRequest(context.Background(), env)` 无限等待。

Ctrl+C 失效是 1-3 的下游：卡死 goroutine 无 ctx 取消，优雅关闭等不完。B 项超时 + 请求 ctx 穿透（SIGINT 可取消）后消除。

## 2. 交付内容

### A. 懒重载 1:1 复刻（adapter）

| Python 符号（interface_deep.py） | Go 落点（deep_adapter_sessions.go） |
|---|---|
| `_session_adapter_config_version`/`_session_adapter_versions`/`_pending_session_reload_*` 五字段（:2129-2135） | `sessionReloadState`（收拢进 `sessionAdapterCache.reload`，独立 mu） |
| `SESSION_ADAPTER_RELOAD_RETRY_INTERVAL_SEC = 30.0`（:1884） | `sessionAdapterReloadRetryInterval = 30 * time.Second` |
| `_current_config_file_stamp`（:11806-11814） | `currentConfigFileStamp()`（mtime 纳秒 + size，OSError→nil） |
| `_drop_session_adapter_cache_entry` 清 versions/failures（:3351-3352） | `sessionAdapterCache.drop` 尾部同步清理 |
| `_mark_session_adapters_stale_for_reload`（:3365-3413） | `markSessionAdaptersStaleForReload`（版本+1、deepcopy 快照、戳、日志） |
| `_reload_session_adapter_if_stale`（:3414-3507） | `reloadSessionAdapterIfStale`（binding 豁免→版本比对→失败台账抑制→child 重载→版本对齐/记账；ctx 取消不记账） |
| `_reload_target_session_adapter`（:3533-3585） | `reloadTargetSessionAdapter`（guard 锁内单点重载，非权限异常 warn 吞掉） |
| `_fan_out_reload_to_session_adapters`（:13461-13536） | `fanOutReloadToSessionAdapters` 重写：无 target → search 域刷 `syncPaidSearchToolForRuntime` + 标脏 return；有 target → 单点重载。**急切循环删除（规则 8）** |
| 请求边界 :4241（命中 child）/ :4357（新建 child，freshly_built=True） | `getOrCreateSessionAdapter` 步骤 7 前插入 / 步骤 10 后插入 |
| `reload_agent_config` 签名（target_session_id, reload_scopes）（:13537-13586） | `AgentAdapter.ReloadAgentConfig(ctx, configBase, env, targetSessionID, reloadScopes)`；AgentManager→`UapClawSwarm`→adapter 全链穿透 ReloadOptions |

**连带修复**：root instance 已建的主重载路径（deep_adapter.go）此前漏调 fanout（Python :13704-13710）——live child 永远拿不到新配置。本批补上。

### B. 转发超时（gateway）

`app_web_handlers.go` 三处 E2A 同步转发（config / permissions / session proxy）加 `configForwardTimeout = 60s`。

### C. WS 并发分发（gateway）

`web_connect.go` 读循环内联分发体提取为 `dispatchConnMessage`，每帧 `go` 执行；读循环只读帧。写出统一经 wswrite 串行化，无新增竞态。对齐 Python asyncio 交叠语义；帧内顺序（chat.send handler-before-callback）不变。

## 3. 已知偏差（规则 9.6/12.3 登记，均 ⤴️ A5 权限隔离域）

| Python 符号与行号 | Go 等价位置 | 偏差 | 回收条件 |
|---|---|---|---|
| `_uses_smart_permission_lifecycle` / `_is_permission_only_reload` / `_has_permission_config_delta` / `_should_defer_permission_reload` / `_evict_failed_permission_session_adapter` / `_permissions_from_newer_disk`（A5 域） | 无（全仓 0 命中） | `_reload_session_adapter_if_stale` / `_reload_target_session_adapter` / `markSessionAdaptersStaleForReload` 中依赖上述助手的分支按 Python 步骤位置留空注释（⤴️ A5），当前语义：permission_delta 恒 false、smart_lifecycle 恒 false、permission_only_children 恒空 | A5 权限隔离域实施时回填 |
| `_apply_multimodal_reload_snapshot` + `scope_set == {"multimodal"}` 分支（:13591-13619） | `DeepAdapter.ReloadAgentConfig` 无对应分支（既有缺口，非本批引入） | multimodal 单域重载走全量路径 | 对齐 `_reload_agent_config` 完整步骤的批次补齐 |
| `asyncio.CancelledError` → smart 生命周期驱逐后上抛（:3487-3489） | `reloadSessionAdapterIfStale` ctx 取消 → 静默返回不记账 | Go 无协程取消语义，按 ctx.Err 判定 | A5 回填驱逐分支时一并对齐 |

非偏差说明：`syncPaidSearchToolForRuntime` 为 Python 基类方法，CodeAdapter 经委托方法参与 search 域刷新（type assertion 命中）。

## 4. 测试

- 单测 `deep_adapter_lazy_reload_test.go` 10 例：版本推进与快照 deepcopy、未落后不重载、落后懒重载（载荷/target/scopes 断言）、失败台账+窗口抑制、external binding 直接对齐、无 target 不急切重载、有 target 单点重载、child fanOut no-op、drop 清理、stamp/常量契约。
- 既有集成 `tests/integration/swarm/server/adapter` 全绿（含 reload suite）。
- `go run ./cmd/integration-audit -verify`（带本机 CGO_LDFAGS）0 跳过 0 失败。

## 5. 既有红（与本批无关，复核于 main 工作区）

- `TestProcessMessageStreamInternal_CommandGoalSet不短路`：runtime 套件顺序污染，单跑绿、套件红（main 同样）。
- `TestTeamPauseChainSuite/TestExecutor_交互轮注册与快照可见`：main 同样红。
- 本机 CGO_LDFAGS 未设时 cmd 链接失败 / audit 跳过：环境问题（Makefile 注明）。
