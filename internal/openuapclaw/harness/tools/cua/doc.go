// Package cua 提供 cua（computer-use）桌面子代理的能力目录与任务级解析。
//
// 工具名为 desktop_tools.CUA_DESKTOP_TOOL_NAMES 中的裸名（对齐上游
// harness/tools/cua/cua_capabilities.py）。本包只承载受信任的能力目录与
// 解析器；桌面工具链本体（desktop_tools/backend/rails）⤴️ 领域十八。
//
// 文件目录：
//
//	cua/
//	└── cua_capabilities.go   # CuaCapability 能力目录 + ResolvedCuaCapabilities 解析
//
// 对应 Python 代码：openjiuwen/harness/tools/cua/cua_capabilities.py
package cua
