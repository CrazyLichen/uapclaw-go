// Package mcp 提供 MCP 运行时——连接状态存储（<workspace>/mcp/state.json）、
// 共享工具函数与连接器注册表。
//
// connect/disconnect 变更 state.json；get_mcp_servers 将其与 config.yaml 手写的
// mcp.servers 合并，上层（adapter/handlers/registry）读一份合并列表。state
// 的 enabled 标志只是 TUI/全局默认开关——web 渠道忽略它，按 chat.send 的
// mcp 字段加载。
//
// 写侧 upsert/remove/set_state 已随 2026-12-12 自定义 MCP 连接器批补齐
// （原缺口 10.3.31g 销账）。registry/credential/paths 对齐
// jiuwenswarm/server/runtime/mcp/ 的自定义 MCP 子集；Hub 安装、OAuth、CLI
// 授权、捆绑技能安装分支不迁（spec 偏差 b-skip-1/b-reg-1/b-cred-1/b-inst-1）。
//
// 文件目录：
//
//	mcp/
//	├── doc.go                  # 包文档
//	├── paths.go                # 共享工具（load_json/has_skill_file 对齐）
//	├── state_store.go          # state.json 读写全量
//	├── credential.go           # 凭证占位符提取与加解密存取
//	├── registry.go             # 连接器注册表（list/show/connect/register_custom 等）
//	├── credential_nowindows.go # readWindowsMachineGuid 非 Windows 平台恒空串
//	└── credential_windows.go   # readWindowsMachineGuid 读 HKLM\SOFTWARE\Microsoft\Cryptography\MachineG
//
// 对应 Python 代码：jiuwenswarm/server/runtime/mcp/{paths,state_store,credential,registry}.py
package mcp
