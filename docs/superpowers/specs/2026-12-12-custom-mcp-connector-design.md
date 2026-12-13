# 自定义 MCP 连接器面（扩展页放出）设计

日期：2026-12-12
状态：待评审
对应 Python 真相源：`~/opensource/jiuwenswarm-develop/jiuwenswarm/server/runtime/mcp/`、`gateway/channel_manager/web/app_web_handlers.py`、`server/runtime/agent_adapter/interface.py`
前端对齐基准：`cjh/feature/MCP/MCP 接口文档.md`（connector.ts 文件头注明）、`cjh/feature/MCP/专家与插件装备-前端接口(3).md`（插件族，本期不做）

## 一、背景与目标

上游 Web「扩展」页管理 MCP 连接器：出厂预置（builtin，渲染为广场 tab）+ 用户自定义注册（customize，我的 tab）。连接后的 MCP 两条消费路径：

1. **聊天主 agent（会话级）**：ChatPanel 扩展面板勾选 → `chat.send` 带 `mcp: [...]` → 当轮注入工具；
2. **专家（预设绑定）**：AgentEditor 勾选 MCP，随专家 manifest 装配。

Go 侧现状：

- 前端 ConnectorMarket 组件已整套移植，仅被 `featureFlags.ts` `FEATURE_CONNECTOR_MARKET_UI=false` 关闭（0.5.0 裁决：扩展链路未实现）。
- 后端 `mcp.*` 12 个 RPC 全部缺失（全仓仅 processcli 有 `mcp.validate`）。
- chat.send `mcp` 字段接收入口已有（`SetSessionSelectedMcp` / `SessionEquipment` 三元组），reconcile 本体挂账 R-6（Python deep_agent.py:4124-4158）。
- MCP 客户端底座已有（`core/foundation/tool/mcp/`，stdio/sse/streamable_http 五实现 + NewMcpClient 工厂）。

**用户裁决（2026-12-12）**：

- 本期只做**自定义 MCP 面**。插件包族（plugin_packages.*）、Hub 安装（mcp.install/uninstall）、OAuth（start_oauth/wait_auth/host_oauth）、skill_installer、cli_driver、package_manifest 全部不做。
- 理由：个人/自托管环境无外部 Hub 服务；插件包是分发/打包生态概念，单机自用不需要；MCP 是工具 server 的最小必需形态。
- 前端打开扩展入口，隐藏安装/OAuth/插件相关 UI。

## 二、语义要点（照抄 Python，无设计自由度）

1. `mcp.list` 带 filter（Python registry.py:457 `list_marketplace_mcps`）：
   - `'builtin'` = 全部预置（含未连接）→ 广场 tab；
   - `'local'` = 已连接的预置 + 全部自定义 → 我的 tab；
   - customize 恒出现在 local，恒不出现在 builtin。
2. `register_custom`（registry.py:1467）仅落盘秒回；成功后**前端自动补一次 connect**（connectorStore.ts registerCustom action，2026-08-20 裁决：不许在无真实连接时冒充已连接）。
3. `connect`（registry.py:789）：按 transport 分支 stdio/sse/streamable-http 探活，成功写 state.json；stdio 探活最长 hold（前端占位卡 + cancel_connect 可中断，registry.py:746）。
4. 自定义 MCP 落盘：`<workspace>/mcp/` 注册记录 + `state.json` 连接态（state_store.py 读写全量）。
5. 凭证（save_credentials，registry.py:1584 + credential.py）：spec 中 env/headers 的占位符（`${TOKEN}` 形式）由用户填 token，machine-key 加密落盘（credential.py:136 `_encrypt_payload`）。
6. 连接失败回滚（rollback_failed_connect，registry.py:1018）与错误分类（`_classify_install_failure` 的 CLI 分支除外）。

## 三、Go 侧改动

### 3.1 新包 `internal/swarm/server/runtime/mcp/`

Python → Go 一比一映射（规则 9：文件一比一、方法归属不变、snake_case→CamelCase）：

| Python 文件 | Go 文件 | 本期范围 |
|---|---|---|
| paths.py（33 行） | paths.go | 全量 |
| state_store.py（442 行） | stateStore.go | 全量；写侧 upsert/remove/set_state 为 10.3.31g 挂账的缺失半区，本批补齐销账。既有 `internal/swarm/server/runtime/mcp/state_store.go` 读侧并入 |
| credential.py（497 行） | credential.go | 只迁：占位符提取 extract_placeholders、token schema、加解密存取；host_oauth 分支不迁（登记偏差 b-cred-1） |
| registry.py（1644 行） | registry.go | 只迁自定义子集：list_marketplace_mcps / get_mcp / register_custom_mcp / delete_custom_mcp / connect_mcp（stdio/sse/streamable-http 分支）/ disconnect_mcp / save_mcp_credentials / cancel_connect / was_connect_cancelled / clear_connect_cancel / rollback_failed_connect 及其私有依赖；_connect_cli / complete_cli_auth / complete_oauth_callback / complete_host_oauth_auth / _install_bundled_skills_safe 及包生态分支不迁（登记偏差 b-reg-1） |
| apps.py / marketplace.py / oauth_flow.py / cli_driver.py / skill_installer.py / package_manifest.py | 不迁 | 依赖外部 Hub/CLI 安装器/包生态（偏差 b-skip-1，回收条件：接 Hub 服务或装备分发需求落地时随批） |

复用既有件（不重复造）：

- MCP 客户端连接/探活：`core/foundation/tool/mcp/` 的 NewMcpClient 工厂（stdio/sse/streamable_http）。
- 配置转换：`internal/swarm/common/mcp_config.go`（build 链 9 符号已对齐）。`get_mcp_servers` 合并段（D-15.16-e7 挂账）若 reconcile 需要，随批补齐销账。

### 3.2 RPC 面（8 个新方法）

注册点：`internal/swarm/schema/req_method.go` + `internal/swarm/server/handle_message.go` + web 侧 E2A 转发（对齐 Python `app_web_handlers.py:569-586` 与 agent_adapter/interface.py 分派）：

- 新增：`mcp.list` / `mcp.show` / `mcp.connect` / `mcp.disconnect` / `mcp.register_custom` / `mcp.delete_custom` / `mcp.save_credentials` / `mcp.cancel_connect`。
- 不注册：`mcp.install` / `mcp.uninstall` / `mcp.wait_auth` / `mcp.oauth.start`（前端不触达）。
- 日志按规则 3 逐条对齐 Python registry/credential 的 logger 调用。

### 3.3 MCP 注册消费链（R-6 回填）

- `internal/swarm/server/adapter/deep_adapter_sessions.go`：补 reconcile 本体，对齐 Python `deep_agent.py:4124-4158`（MCP 快照声明 + 懒重载 + touch + 登记在飞任务），消费既有 `SetSessionSelectedMcp` / `initialSkillScanMCPNames` 入口；消 R-6/R-5 相关挂账注释。
- 连接成功后的自定义 MCP 经 mcp_config 转换注入 DeepAgent 工具面。

### 3.4 前端

- `featureFlags.ts`：`FEATURE_CONNECTOR_MARKET_UI = true`，更新注释（引用本 spec）。
- 入口恢复：App.tsx:624-629 / :4973、components/SessionSidebar/index.tsx:105 既有分支。
- 裁剪（按规则 8 删死代码，不留兼容壳）：
  - connectorApi.ts 删去 install/uninstall/waitAuth/startOAuth 方法与对应类型分支；
  - ConnectorMarket/index.tsx 隐藏安装按钮、OAuth 弹窗入口、插件包 tab；
  - 广场 tab 在 Go 无预置包目录时隐藏，只留「我的MCP」单 tab（builtin filter 仍实现，语义不裁）；
  - 专家编辑器 MCP 选择器随 mcp.list 自然可用；插件绑定选择器随插件族裁剪。

## 四、已知偏差登记

| 编号 | Python 符号 | 偏差 | 理由 | 回收条件 |
|---|---|---|---|---|
| b-skip-1 | apps.py / marketplace.py / oauth_flow.py / cli_driver.py / skill_installer.py / package_manifest.py 整文件 | 不迁 | 依赖外部 Hub 服务与包分发生态，自托管无对接目标 | 接入 Hub 服务或装备分发需求落地时随批 |
| b-reg-1 | registry.py 的 CLI/OAuth/包安装分支（_connect_cli 等） | 不迁 | 随 b-skip-1 的依赖件缺失而不可达 | 同上 |
| b-cred-1 | credential.py host_oauth 分支 | 不迁 | host OAuth 属桌面端一键授权链 | 桌面端对齐批随批 |
| b-inst-1 | mcp.list 对 builtin 预置包目录的扫描 | Go 预置包目录恒空，恒返回空列表 | 无出厂预置包 | 出厂预置需求落地时随批 |
| b-reg-2 | compute_chat_send_mcp_needed 的 connectors 合成半区（interface.py:192-225 collect_connectors_for_packages） | 只实现 params.mcp 归一段，装备包 connectors 恒空 | Go 装备包无 MCP 绑定面（equipment gate 步骤 6 D-eq-3 / plugin D-eq-4 恒空） | 装备 manifest 携带 mcps 引用时随批补 |
| b-keep-1 | 前端 install/uninstall/waitAuth/startOAuth API 方法与 store actions | 隐藏不删（UI 入口摘除，代码保留） | 用户裁决 2026-12-12：连接器无"安装"概念后前端应隐藏而非删除，接 Hub 时随批启用 | Hub/安装链落地时随批 |

以上偏差均需用户确认后随 spec 定稿生效（规则 9.6/12.3）。

## 四a、实施期修正（2026-12-12 审查确认，已获用户追认）

1. **R-6 锚点修正**：计划初稿写 deep_agent.py:4124-4158 为猜测锚；实际对齐真相源为
   RPC handler 层 `server/handlers/mcp_hub.py`（handle_mcp_list/show/connect/register_custom/delete_custom/save_credentials/disconnect/cancel_connect）+
   `server/dispatch.py:181-191` 分派 + 会话级注册 `agent_adapter/interface_deep.py:6177-6450`（register_mcp_by_name/unregister_mcp_by_name/reconcile_session_mcp:6318-6450）。
   凭证环境 live 联动对齐 interface_deep.py:5322-5402。
2. **chat.send mcp 接线**：chat.send 两站点（非流式 deep_adapter.go / 流式 ProcessMessageStreamImpl）在
   EnsureChatEquipment 门卫后调 `ReconcileSessionMcp(ctx, sid, ComputeChatSendMcpNeeded(params))`，
   对齐 Python interface.py:3647（非流式）/:3866（流式）；external_harness 分支早退（interface_deep.py:6335-6338）。
3. **args 单一 []string 口径（用户裁决）**：stdio 客户端 extractStringSliceParam 只认 []string；
   生产方（common.BuildMCPServerConfig / adapter buildMcpServerConfig）负责把 JSON 解码的 []any
   归一成 []string。双形态并存会让其中一形被静默吞参 → 裸命令 spawn 挂起（集成实测复现后统一）。
4. **集成验证补强**：新增 TestChatSendWithMcpToolUsable——WS chat.send 带 mcp 字段 → reconcile 注入 →
   MockLLM 脚本化调用 mcp_<server>_echo → 真实 stdio fake server 执行 tools/call → 收尾轮，全链断言。
5. **R-6 收尾批（用户裁决 2026-12-12「两个都需要做」）**：
   - `should_replace_unused` 判据（getOrCreateSessionAdapter 步骤 6 R-6 插槽，:4155-4215）+ `mark_session_mcp_reconcile_started`（:4235-4240）+ 画像匹配（:7068-7093，偏差 b-prof-1：`#index`/stable-id 路由半区 ⤴️ 23.4d 同源）；
   - `_start_mcp_prewarm`（:6436-6470 + :13110-13121；偏差 b-prewarm-1：共享预热注册表 worker/preparation Go 无对应对，直接 fire-and-forget）；
   - **probe 缓存化修正**：probeMcpLiveConnection 由临时客户端改经全局 Runner.resource_mgr AddMcpServer 留缓存（对齐 mcp_config.py:545-608——Python probe 的连接留进程级缓存供 reconcile existing-entry 复用），skill-only/CLI 放行（(True,"") 语义）。

## 五、实施顺序

1. runtime/mcp Go 包：paths → stateStore（含写侧）→ credential → registry（自定义子集）。
2. RPC 注册 8 方法 + E2A 转发。
3. R-6 reconcile 回填。
4. 前端：flag 打开 + 入口恢复 + 裁剪。
5. IMPLEMENTATION_PLAN.md 章节行状态同步（遗留项登记在目标章节行）。

## 六、验证

- 单元：各文件单测（t.TempDir()，禁真实 /tmp）；state_store 读写往返、registry 注册/删除/连接态机、credential 加解密往返、占位符提取。
- 集成：mcp.list/show/register_custom/connect/disconnect/delete_custom/save_credentials WS 全链（伪造 stdio MCP server 进程做探活与工具列举）。
- chat.send `mcp` 注入：注册→connect→chat.send 带 mcp 字段→DeepAgent 工具面可见（R-6 reconcile 生效）。
- 端到端手验：Web 扩展页注册 stdio echo MCP → 连接 → 会话扩展面板开关 → 聊天调用其工具。
- 门禁：go build / go vet / `CGO_ENABLED=1 go test -tags "sqlite_fts5 test" ./...`；`go run ./cmd/integration-audit -verify`。
