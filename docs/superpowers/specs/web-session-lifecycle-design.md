# Web Channel Session Lifecycle 对齐设计（spec）

## 背景与目标

个人版 web 界面/Windows 客户端在 WS 上发 `session.delete`，Go web channel 未注册 lifecycle 族方法 → `unknown method`。本批把 Python `gateway/channel_manager/web/lifecycle_handlers.py`（250 行）+ `agent_ws_server.py _handle_lifecycle_request`（:6104-6251）+ `session_archive.py` 缺失 6 方法（:1521-1744）完整对齐。

## 方法清单对照（Python:行号 ↔ Go 符号）

| Python | Go | 说明 |
|---|---|---|
| lifecycle_handlers.py:242-250 register ×6 | web/web_lifecycle_handlers.go `RegisterLifecycleHandlers` | 6 WS 方法 |
| :18-30 call/fetch_agent_unary | `lifecycleHandlerRegistry.call` | E2A 转发，120s |
| :32-39 scope_key | 同文件（偏差 D-LC-1 单值化） | |
| :41-103 watch | `lifecycleHandlerRegistry.watch` | 2s 轮询 + revision 去重 + 补投递 |
| :105-112 ensure_watch | `ensureWatch` / `WebChannel.EnsureLifecycleWatch` | project.list 触发（app_web_handlers.py:3164） |
| :114-142 _completed_session_ids / mark_sessions_idle | `completedSessionIDs` / 钩子（偏差 D-LC-2） | |
| :144-240 handler(method) | `handler(method)` 闭包 | 黑名单过滤/事件派生/project.restored |
| agent_ws_server.py:6104-6251 _handle_lifecycle_request | server/handle_lifecycle.go `HandleLifecycleRequest` | 8 方法独占分发（:2856 前置） |
| session_archive.py:1521 project_session_inventory | archive/query.go `ProjectSessionInventory` | |
| :1575 project_sessions / :1588 cron_sessions / :1605 _cron_session_entries | `ProjectSessions` / `CronSessions` / `cronSessionEntries` | 目录匹配复用 server/control/store.CronSessionMatchesJob（共享源 common/cron_session.py） |
| :1620 delete_cron_sessions | `DeleteCronSessions` | 项目分组持锁 + 保序 |
| :1674 project_batch | `ProjectBatch` | |
| agent_ws_server.py:1724 装配 | server/archive_wiring.go `AssembleArchiveService` | StartRecovery（:1725）、Close（:2248） |
| ReqMethod 新增 7 枚举 | schema/req_method.go | 全量计数 286→293 |

## 已知偏差

| # | 偏差 | 理由 | 回收条件 |
|---|---|---|---|
| D-LC-1 | scope_key 四元组（user/group/bot/gateway）退化为单值 watcher | Go WebChannel 无 user_id/_web_routing（个人版单用户） | 引入多租户路由面时补 scope 维度 |
| D-LC-2 | mark_sessions_idle / clear_expert_processing / on_session_deleted 注册为 no-op 钩子 | Go WebChannel 无 _session_busy/_expert_processing_requests 等价物；Python 注册处 on_session_deleted 亦为 None | web channel 引入 busy/processing 账本时注入真实实现 |
| D-LC-3 | SessionStopper 适配忽略 generation、stopRunner 恒停（Python runtime.stop_session_for_lifecycle 签名） | Go 等价面 quiesceSessionForDelete 内部解析当前代次 | Runtime 提供带 generation 的独立停止面时替换 |
| D-LC-3a | WriterFlusher 已注入生产缝（`session.FlushMetadataQueue/FlushHistoryQueue` 函数适配）——审查批补齐，非偏差 | Python `_finalize_session_body` flush_pending_writes(10) 同位语义 | 无（终结态） |
| D-LC-3b | ~~批量方法未透传 `preloaded_meta`/显式 `project_id`~~ **✅ 已回收（2026-12-01 用户裁决对齐）**：`Session` 增加函数式 option `WithProjectID` / `WithPreloadedMeta`（对齐 Python `_session` 的 project_id/preloaded_meta 参数），`ProjectBatch`/`DeleteCronSessions` 传清点快照，批量路径元数据零重复读盘 | 终结态 | 无 |
| D-LC-4 | project.lifecycle inventory/hidden/has_running_sessions 退化（D-16 项目存储缺失）：exists 恒 false、hidden 恒 false、has_running_sessions 恒 false、inventory 只扫未完成 operation | D-16（project_store.py 整层缺失）已登记 | D-16 回填时接入 project_store 读取 |
| D-LC-5 | 旧 Go 同步删除路径删除：`handleSessionDelete`（七阶段事务直连）由 lifecycle 异步受理路径替代；`provisioner.DeleteSession` 保留（processcli/runtime 门面/TeamDelete 仍消费） | 用户裁决：无法对齐上游的旧实现直接删（Python 无独立 WS delete handler，lifecycle 分派独占） | 无（终结态） |

## 契约要点

- 单条 `session.delete` 成功 payload：`{session_id, project_id, accepted?, finalizing?, stop_pending?}`（py:6209-6231）；失败 payload 剥 session_id/ok。
- 事件派生：`.archive→.archived / .unarchive→.unarchived / .delete→.deleted`；`project.sessions.*` 特判为 `session.archived/session.deleted`；payload 带 `operation_id`（受理未完成）时响应期不发事件，由 watch 轮询按 revision 补发。
- 参数黑名单 6 字段（`_lifecycle_stage/operation_id/generation/stopped_cron_jobs/deleted_cron_jobs/completed_cron_job_ids`）转发前剥除。
- `session.delete` 事件 `session.deleted` 定向发给发起连接；`project.restored` 广播。

## 测试

- 单测：archive 包 query_test.go 6 例（清点/批量筛选/BAD_REQUEST/cron 分组保序/目录名约定/finalizer 收敛）。
- 服务端单测：handle_session_test.go 5 例改 lifecycle 异步语义。
- 集成：tests/integration/swarm/web/http_dispatch_e2e_test.go 新增 `TestHTTP会话生命周期链`（archive→archived.list→unarchive→delete_archived 全链）；原 DELETE 404 断言翻转为 200。
