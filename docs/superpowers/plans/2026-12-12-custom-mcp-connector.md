# 自定义 MCP 连接器面 实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 在 Go 侧实现自定义 MCP 连接器管理面（注册/连接/凭证），打通 mcp.* RPC 与 chat.send `mcp` 注入链，前端放出「扩展」页（我的MCP）。

**Architecture:** 新包 `internal/swarm/server/runtime/mcp/` 一比一对齐 Python `jiuwenswarm/server/runtime/mcp/` 的自定义子集（spec §3.1 四偏差 b-skip-1/b-reg-1/b-cred-1/b-inst-1 已确认）；RPC 注册照 `plugin_packages.*` 既有模式；R-6 reconcile 回填补齐 `deep_adapter_sessions.go` 挂账；前端翻 feature flag + 删死代码。

**Tech Stack:** Go 1.x / zustand 前端（组件已移植）/ WebSocket RPC（E2A 转发）/ MCP stdio·sse·streamable-http（复用 `core/foundation/tool/mcp/` 客户端）。

**Spec:** `docs/superpowers/specs/2026-12-12-custom-mcp-connector-design.md`（真相源与偏差登记，实施中不得超出）

**Python 真相源路径缩写：** `$PY` = `~/opensource/jiuwenswarm-develop/jiuwenswarm`；`$PYG` = `~/opensource/jiuwenswarm-develop/gateway`

**通用约定（每个任务适用）：**
- 注释全中文（规范 1）；声明顺序按规范 2；doc.go 按规则 1。
- 对齐迁移时每个 Go 符号的 godoc 注释里写 Python 锚点（文件:行），如 `// ListMarketplaceMcps 对齐 jiuwenswarm/server/runtime/mcp/registry.py:457 list_marketplace_mcps`。
- 测试一律 `t.TempDir()`，禁止传真实 `/tmp`（memory: skills 测试技能根禁用真实 /tmp）。
- 每任务完成即 commit；推送放最后一批。

---

### Task 1: paths.go — 共享工具函数

**Files:**
- Create: `internal/swarm/server/runtime/mcp/paths.go`
- Test: `internal/swarm/server/runtime/mcp/paths_test.go`
- Create: `internal/swarm/server/runtime/mcp/doc.go`

- [ ] **Step 1: 读 Python 原文** `$PY/server/runtime/mcp/paths.py`（33 行，全文 3 符号：`load_json` / `has_skill_file` / `maybe_mkdir`，以实际读到的为准，不凭记忆）。
- [ ] **Step 2: 写失败测试**（示例，覆盖每个导出符号的错误分支）：

```go
func TestLoadJson_文件缺失返回nil(t *testing.T) {
    got := LoadJson(filepath.Join(t.TempDir(), "absent.json"))
    require.Nil(t, got)
}
func TestLoadJson_非dict返回nil(t *testing.T) {
    dir := t.TempDir()
    p := filepath.Join(dir, "a.json")
    require.NoError(t, os.WriteFile(p, []byte("[1,2]"), 0o600))
    require.Nil(t, LoadJson(p))
}
```

- [ ] **Step 3: 跑红** `go test ./internal/swarm/server/runtime/mcp/ -run LoadJson` → undefined。
- [ ] **Step 4: 最小实现**（1:1 对齐，注释带锚点；`_mcp_root`/`_packages_dir` 等 workspace 相关符号按 Python `paths.py` 同名函数落位）。
- [ ] **Step 5: 跑绿 + commit** `feat(mcp): runtime/mcp paths 共享工具对齐`

### Task 2: stateStore.go — 连接态存储（读侧并入 + 写侧补齐）

**Files:**
- Modify/Create: `internal/swarm/server/runtime/mcp/stateStore.go`（既有读侧 `internal/swarm/server/runtime/mcp/state_store.go` 的内容并入本文件后删除旧文件——旧符号 grep 0 命中）
- Test: `internal/swarm/server/runtime/mcp/stateStore_test.go`

- [ ] **Step 1: 读 Python** `$PY/server/runtime/mcp/state_store.py`（442 行），产出符号清单表写进任务注释：`upsert` / `remove` / `set_state` / `get` / `list` / `snapshot` 等，逐个标行号；对照既有 Go 读侧，列出缺失半区（10.3.31g 挂账：upsert/remove/set_state 写侧）。
- [ ] **Step 2: 失败测试**（写侧核心行为）：

```go
func TestStateStore_UpsertRemove往返(t *testing.T) {
    dir := t.TempDir()
    st := NewStateStore(dir)
    st.Upsert("my-mcp", StateEntry{ConnectionState: "connected"})
    require.Equal(t, "connected", st.Get("my-mcp").ConnectionState)
    st.Remove("my-mcp")
    require.False(t, st.Has("my-mcp"))
}
```

- [ ] **Step 3: 跑红**。`Step 4` 按符号表 1:1 迁移（含 Python `logger.*` 调用逐条映射为 `logger.Debug(logComponent...)`，规则 3）。`Step 5` 跑绿。`Step 6` 并入读侧、删旧文件、grep 旧符号 0 命中。`Step 7` commit `feat(mcp): state_store 读写全量对齐（销 10.3.31g 写侧挂账）`。

### Task 3: credential.go — 凭证存取（自定义子集）

**Files:**
- Create: `internal/swarm/server/runtime/mcp/credential.go`
- Test: `internal/swarm/server/runtime/mcp/credential_test.go`

- [ ] **Step 1: 读 Python** `$PY/server/runtime/mcp/credential.py`（497 行）。本期符号范围：`_get_machine_id` / `_derive_key` / `_encrypt_payload` / `_decrypt_payload` / `extract_placeholders`(:202) / `load_token_schema`(:229) / `required_tokens_from_schema`(:246) / token 存取读写对；**排除** host_oauth 分支（偏差 b-cred-1，登记进任务尾注）。
- [ ] **Step 2: 失败测试**：

```go
func TestExtractPlaceholders_提取env与headers占位符(t *testing.T) {
    cfg := map[string]any{
        "env":     map[string]any{"TOKEN": "${MY_TOKEN}"},
        "headers": map[string]any{"Authorization": "${BEARER}"},
    }
    got := ExtractPlaceholders(cfg)
    require.ElementsMatch(t, []string{"MY_TOKEN", "BEARER"}, got)
}

func TestEncryptDecryptPayload_往返(t *testing.T) {
    blob := EncryptPayload(map[string]string{"MY_TOKEN": "s3cret"})
    got, err := DecryptPayload(blob)
    require.NoError(t, err)
    require.Equal(t, map[string]string{"MY_TOKEN": "s3cret"}, got)
}
```

- [ ] **Step 3:** 跑红 → 按 Python 步骤顺序实现（`_derive_key` 的 salt/KDF 逐行对齐，不得换算法）→ 跑绿 → commit `feat(mcp): credential 占位符提取与加解密对齐（host_oauth 分支不迁 b-cred-1）`

### Task 4: registry.go — 连接器注册表（自定义子集，最大件）

**Files:**
- Create: `internal/swarm/server/runtime/mcp/registry.go`
- Test: `internal/swarm/server/runtime/mcp/registry_test.go`

- [ ] **Step 1: 读 Python** `$PY/server/runtime/mcp/registry.py`（1644 行），产出**符号迁移表**（写进 `registry.go` 头部块注释或单独 `AGENTS.md`）：

| 本期迁入（Python 行号） | 不迁（偏差） |
|---|---|
| `_detect_integration_type`:203 `_build_summary`:327 `_build_detail`:374 `list_marketplace_mcps`:457 `get_mcp`:529 `get_mcp_skills`:613 `get_mcp_tools`:632 `build_config_entry`:717 `cancel_connect`:746 `was_connect_cancelled`:779 `clear_connect_cancel`:784 `connect_mcp`:789 `rollback_failed_connect`:1018 `disconnect_mcp`:1413 `register_custom_mcp`:1467 `delete_custom_mcp`:1544 `save_mcp_credentials`:1584 及其直接私有依赖（`_mcp_root`/`_pkg_dir`/`_marketplace_mcp_cfg`/`_normalize_transport`/`_connected_server_names`/`_connecting_server_names`/`_entry_missing_tokens`/`_wipe_stored_credentials` 等，读原文定边界） | `_connect_cli`:1131 `_classify_install_failure`:1085 `complete_cli_auth`:1309 `complete_oauth_callback`:1350 `complete_host_oauth_auth`:1369 `_install_bundled_skills_safe`:1006（b-reg-1；b-inst-1：builtin 包目录恒空） |

- [ ] **Step 2: 失败测试**（核心行为，stdio 探活用假脚本）：

```go
func TestRegisterCustomMcp_落盘与列表可见(t *testing.T) {
    dir := t.TempDir()
    reg := NewRegistry(dir, stateStore, credStore)
    reg.RegisterCustomMcp("my-mcp", map[string]any{
        "transport": "stdio", "command": "/bin/true",
    })
    local := reg.ListMarketplaceMcps("local")
    require.Len(t, local, 1)
    require.Equal(t, "my-mcp", local[0]["name"])
    builtin := reg.ListMarketplaceMcps("builtin") // b-inst-1：恒空
    require.Empty(t, builtin)
}

func TestConnectMcp_Stdio探活失败回滚(t *testing.T) {
    reg := NewRegistry(dir, stateStore, credStore)
    reg.RegisterCustomMcp("bad", map[string]any{
        "transport": "stdio", "command": "/nonexistent-binary",
    })
    resp := reg.ConnectMcp("bad")
    require.NotEqual(t, "connected", resp["connection_state"])
    require.False(t, stateStore.Has("bad"))
}
```

- [ ] **Step 3:** 跑红。`Step 4` 分两个子步实现：4a 纯查读面（list/get/build_config_entry/summary/detail，含 `_mask_mcp_spec`:298 脱敏）；4b 连接状态机（connect_mcp 的 stdio/sse/streamable-http 三分支 + cancel/cancelled 标记 + rollback_failed_connect，步骤顺序逐行对齐 Python 789-1005，探活/客户端创建调 `core/foundation/tool/mcp` 的 NewMcpClient 工厂，不得自行造连接逻辑）。`Step 5` 跑绿（含 race：`go test -race ./internal/swarm/server/runtime/mcp/`）。`Step 6` commit `feat(mcp): registry 自定义连接器子集对齐（CLI/OAuth 分支不迁 b-reg-1）`

### Task 5: RPC 注册 — mcp.* 8 方法

**Files:**
- Modify: `internal/swarm/schema/req_method.go`（在 `ReqMethodPluginPackagesUninstall` 后加 8 个枚举，注释格式照既有 `// ReqMethodXxx ...（Python XXX_CREATE）`）
- Modify: `internal/swarm/server/handle_message.go:297` 附近加 case 分派
- Create: `internal/swarm/server/handle_mcp.go`
- Modify: web E2A 白名单（grep `plugin_packages.install` 在 `internal/swarm/channels/web` 的登记位置，同位补 `mcp.list/show/connect/disconnect/register_custom/delete_custom/save_credentials/cancel_connect`）
- Test: `internal/swarm/server/handle_mcp_test.go`

- [ ] **Step 1: 读 Python 分派** `$PY/server/runtime/agent_adapter/interface.py` 中 `MCP_*` → handler 函数映射段 + `$PYG/channel_manager/web/app_web_handlers.py:569-586` 转发表（本计划只登记 8 个，install/uninstall/wait_auth/oauth.start 不注册）。
- [ ] **Step 2: 失败测试**（走 AgentServer 层，参照 `handle_equipment_catalog` 测试模式）：

```go
func TestHandleMcp_RegisterCustomAndList(t *testing.T) {
    s := newTestAgentServerWithWorkspace(t) // 沿用既有测试工厂
    resp, err := s.Dispatch(ctx, req("mcp.register_custom", map[string]any{
        "name": "my-mcp", "transport": "stdio", "command": "/bin/true",
    }))
    require.NoError(t, err)
    resp, err = s.Dispatch(ctx, req("mcp.list", map[string]any{"filter": "local"}))
    require.Len(t, resp.Payload["connectors"], 1)
}
```

- [ ] **Step 3:** 跑红 → `Step 4` 实现 `handle_mcp.go`（每方法体 = 解参 → 调 `runtime/mcp` 对应函数 → 组响应 payload；payload 键名对齐 Python agent_adapter 返回形状，前端 connectorApi.ts 的 Raw 映射为验收基准）→ 跑绿 → `Step 5` commit `feat(mcp): mcp.* 8 方法 RPC 注册与 E2A 转发`

### Task 6: R-6 reconcile 回填 — chat.send mcp 消费链

**Files:**
- Modify: `internal/swarm/server/adapter/deep_adapter_sessions.go`（:319/:324 挂账注释处替换为真实现）
- Test: `internal/swarm/server/adapter/deep_adapter_sessions_mcp_test.go`（新建）

- [ ] **Step 1: 读 Python** `$PY/server/runtime/agent_adapter/interface.py:5824-5880`（`apply_mcp_change` / `reconcile_session_mcp`）与 deep adapter 侧 `reconcile_session_mcp` diff 本体（Python deep_agent.py:4124-4158，即 Go 挂账注释所指；以原文为准）。要点：needed = `params.mcp` ∪ equipment connectors（`compute_chat_send_mcp_needed` interface.py:182）；diff 幂等（新增 register / 移除 unregister）；懒重载 + touch + 登记在飞任务。
- [ ] **Step 2: 失败测试**：

```go
func TestReconcileSessionMcp_幂等diff(t *testing.T) {
    d := newTestDeepAdapter(t)
    d.SetSessionSelectedMcp([]string{"mcp-a"})
    require.True(t, d.reconcileSessionMcp(ctx, "sess-1", []string{"mcp-a"})) // 无变化
    // 新增 mcp-b：state.json 已有 my-mcp 时 register 分支被调（用 fake registry 断言调用次数）
}
```

- [ ] **Step 3:** 跑红 → `Step 4` 实现 `reconcileSessionMcp`（+ `applyMcpChange` 单 MCP 控制半区，若 Python reconcile 依赖它）→ 跑绿 → `Step 5` 消挂账注释、若 D-15.16-e7 `get_mcp_servers` 合并段被依赖则随批补齐并销账 → commit `feat(mcp): R-6 reconcile_session_mcp 回填（Python interface.py:5845/deep_agent.py:4124）`

### Task 7: 前端放出扩展页 + 裁剪

**Files:**
- Modify: `internal/swarm/channels/web/frontend/src/featureFlags.ts:18`（`FEATURE_CONNECTOR_MARKET_UI = true`，注释追加 `2026-12-12 裁决：自定义 MCP 面落地，见 docs/superpowers/specs/2026-12-12-custom-mcp-connector-design.md；安装/OAuth/插件族仍隐藏`）
- Modify: `internal/swarm/channels/web/frontend/src/services/connectorApi.ts`（删 install/uninstall/waitAuth/startOAuth 四方法及其 Raw 类型分支；保留 connect/disconnect/registerCustom/deleteCustom/saveCredentials/list/show/cancelConnect）
- Modify: `internal/swarm/channels/web/frontend/src/components/ConnectorMarket/index.tsx`（隐藏安装按钮与 OAuth 弹窗入口、插件包 tab；广场 tab 按 b-inst-1 隐藏，只留「我的MCP」）
- Verify: `internal/swarm/channels/web/frontend/src/stores/connectorStore.ts`（install/uninstallPackage action 随 API 删除一并清理；registerCustom 自动补 connect 的既有逻辑不动）

- [ ] **Step 1:** 前端构建 `cd internal/swarm/channels/web/frontend && npm run build`（或仓内既定命令），确认无未定义引用（规则 8：删符号必须 grep 0 命中，含 `installPackage`/`waitAuth`/`startOAuth` 在组件里的调用点）。
- [ ] **Step 2:** 前端既有测试跑绿（`npm test`，按仓内实际 runner）。
- [ ] **Step 3:** commit `feat(web): 放出扩展页（我的MCP），裁剪安装/OAuth/插件入口`

### Task 8: 集成测试 + 文档收尾

**Files:**
- Create: `tests/integration/mcp_connector_itest.go`
- Modify: `IMPLEMENTATION_PLAN.md` 对应章节行状态；遗留项登记在目标章节行（feedback-legacy-in-spec-not-plan）
- Modify: `internal/swarm/server/runtime/mcp/doc.go` 文件树核对；如契约新增，同步 `AGENTS.md`（双向同步铁律）

- [ ] **Step 1: 集成用例**（`//go:build integration` + `suite.Run(`，跨 ≥3 子系统：web RPC 面 + runtime/mcp + adapter 注入链）：

```go
func (s *McpConnectorSuite) TestRegisterConnectAndChatSendInjection() {
    // 1. mcp.register_custom 注册 stdio 假 server（testhelpers 里的假 MCP 进程）
    // 2. mcp.connect → connected
    // 3. chat.send 带 mcp:["my-mcp"] → DeepAgent 工具面出现该 MCP 的工具
    // 4. mcp.disconnect → 下轮 chat.send 不再注入
}
```

- [ ] **Step 2:** 全量本地门禁：
  - `go build ./... && go vet ./...`
  - `CGO_ENABLED=1 go test -tags "sqlite_fts5 test" ./...`
  - `go run ./cmd/integration-audit -verify`
- [ ] **Step 3:** 假 MCP server 进程实现放 `tests/integration/testhelpers/`（stdio JSON-RPC echo，可复用既有 fake；先 grep 有没有现成的）。
- [ ] **Step 4:** push 分支（规则 11：不追 CI）。

---

## 验证清单（交付判定）

1. `mcp.*` 8 方法 WS 全链绿（单测 + 集成）。
2. 手验：Web → 扩展页 → 注册 stdio echo MCP → 连接 → 会话扩展面板开关 → 聊天调用其工具 → 断联后工具消失。
3. 旧符号 0 命中：`state_store.go` 旧文件、前端 install/waitAuth/startOAuth。
4. 偏差 b-skip-1/b-reg-1/b-cred-1/b-inst-1 已在 spec 登记，无新增未登记偏差。
