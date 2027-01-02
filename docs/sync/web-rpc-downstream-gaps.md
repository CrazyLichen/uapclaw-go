# Web WS RPC 下游缺口清单

> 由 `go run ./cmd/rpc-matrix` 生成，勿手工编辑。
> 本清单只列**网关层补齐也不能真正工作**的方法：它们在上游是薄代理，但本仓缺 req method 常量、AgentServer 处理器或底层子系统。

## 一、有 req method 常量、AgentServer 无处理器（6 个）

| 方法 | 下游说明 | 上游注册 |
|---|---|---|
| `harness.export` | 代理 HARNESS_PACKAGES_EXPORT（有常量，AgentServer 无分支） | app_web_handlers.py:6567 |
| `harness.import` | 代理 HARNESS_PACKAGES_IMPORT（有常量，AgentServer 无分支） | app_web_handlers.py:6555 |
| `project.get_cron_sessions` | 代理 PROJECT_GET_CRON_SESSIONS（有常量，AgentServer 无分支） | app_web_handlers.py:5704 |
| `project.get_sessions` | 代理 PROJECT_GET_SESSIONS（有常量，AgentServer 无分支） | app_web_handlers.py:5703 |
| `project.info` | 代理 PROJECT_INFO（有常量，AgentServer 无分支） | app_web_handlers.py:5702 |
| `project.pinned_sessions` | 代理 PROJECT_PINNED_SESSIONS（有常量，AgentServer 无分支） | app_web_handlers.py:5716 |

## 二、既无常量也无处理器（22 个）

| 方法 | 下游说明 | 上游注册 |
|---|---|---|
| `a4p.authorization.complete` | 代理 A4P_AUTHORIZATION_COMPLETE（本仓无该 req method） | app_web_handlers.py:6377 |
| `a4p.authorization.pending` | 代理 A4P_AUTHORIZATION_PENDING（本仓无该 req method） | app_web_handlers.py:6379 |
| `a4p.authorization.reject` | 代理 A4P_AUTHORIZATION_REJECT（本仓无该 req method） | app_web_handlers.py:6378 |
| `a4p.authorization.reprepare` | 代理 A4P_AUTHORIZATION_REPREPARE（本仓无该 req method） | app_web_handlers.py:6376 |
| `a4p.config.get` | 代理 A4P_CONFIG_GET（本仓无该 req method） | app_web_handlers.py:6374 |
| `a4p.config.update` | 代理 A4P_CONFIG_UPDATE（本仓无该 req method） | app_web_handlers.py:6375 |
| `permissions.tools.update_user` | 代理 PERMISSIONS_TOOLS_UPDATE_USER（本仓无该 req method） | app_web_handlers.py:6269 |
| `rsi.dataset.validate` | 代理 RSI_DATASET_VALIDATE（本仓无该 req method） | app_web_handlers.py:6481 |
| `rsi.harness.install` | 代理 RSI_HARNESS_INSTALL（本仓无该 req method） | app_web_handlers.py:6496 |
| `rsi.harness.rollback` | 代理 RSI_HARNESS_ROLLBACK（本仓无该 req method） | app_web_handlers.py:6498 |
| `rsi.harness.versions.list` | 代理 RSI_HARNESS_VERSIONS_LIST（本仓无该 req method） | app_web_handlers.py:6497 |
| `rsi.report.get` | 代理 RSI_REPORT_GET（本仓无该 req method） | app_web_handlers.py:6490 |
| `rsi.task.create` | 代理 RSI_TASK_CREATE（本仓无该 req method） | app_web_handlers.py:6482 |
| `rsi.task.delete` | 代理 RSI_TASK_DELETE（本仓无该 req method） | app_web_handlers.py:6485 |
| `rsi.task.get` | 代理 RSI_TASK_GET（本仓无该 req method） | app_web_handlers.py:6484 |
| `rsi.task.list` | 代理 RSI_TASK_LIST（本仓无该 req method） | app_web_handlers.py:6483 |
| `rsi.training.pause` | 代理 RSI_TRAINING_PAUSE（本仓无该 req method） | app_web_handlers.py:6487 |
| `rsi.training.resume` | 代理 RSI_TRAINING_RESUME（本仓无该 req method） | app_web_handlers.py:6488 |
| `rsi.training.start` | 代理 RSI_TRAINING_START（本仓无该 req method） | app_web_handlers.py:6486 |
| `rsi.training.terminate` | 代理 RSI_TRAINING_TERMINATE（本仓无该 req method） | app_web_handlers.py:6489 |
| `rsi.tree.get` | 代理 RSI_TREE_GET（本仓无该 req method） | app_web_handlers.py:6495 |
| `rsi.usage.get` | 代理 RSI_USAGE_GET（本仓无该 req method） | app_web_handlers.py:6491 |

## 三、依赖未迁移子系统（17 个）

| 方法 | 下游说明 | 上游注册 |
|---|---|---|
| `heartbeat.job.cancel` | 缺 heartbeat job store | app_web_handlers.py:6205 |
| `heartbeat.job.create` | 缺 heartbeat job store | app_web_handlers.py:6199 |
| `heartbeat.job.delete` | 缺 heartbeat job store | app_web_handlers.py:6201 |
| `heartbeat.job.get` | 缺 heartbeat job store | app_web_handlers.py:6198 |
| `heartbeat.job.list` | 缺 heartbeat job store | app_web_handlers.py:6196 |
| `heartbeat.job.meta` | 缺 heartbeat job store | app_web_handlers.py:6197 |
| `heartbeat.job.preview` | 缺 heartbeat job store | app_web_handlers.py:6203 |
| `heartbeat.job.run_now` | 缺 heartbeat job store | app_web_handlers.py:6204 |
| `heartbeat.job.toggle` | 缺 heartbeat job store | app_web_handlers.py:6202 |
| `heartbeat.job.update` | 缺 heartbeat job store | app_web_handlers.py:6200 |
| `openai_account.auth.logout` | 23.6 OpenAI 账号 OAuth | app_web_handlers.py:5685 |
| `openai_account.auth.pending_login` | 23.6 OpenAI 账号 OAuth | app_web_handlers.py:5683 |
| `openai_account.auth.poll_login` | 23.6 OpenAI 账号 OAuth | app_web_handlers.py:5684 |
| `openai_account.auth.start_login` | 23.6 OpenAI 账号 OAuth | app_web_handlers.py:5682 |
| `openai_account.auth.status` | 23.6 OpenAI 账号 OAuth | app_web_handlers.py:5681 |
| `openai_account.models.list` | 23.6 OpenAI 账号 OAuth | app_web_handlers.py:5686 |
| `task.asr.transcribe` | ASR 子系统 | app_web_handlers.py:5680 |

