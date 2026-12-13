// Package tools 提供 harness 工具层公共契约：ToolOutput 统一返回形态与字段渲染。
//
// Python 真相源：openjiuwen/harness/tools/base_tool.py（ToolOutput re-export 自
// core.foundation.tool.schema + render_fields）。演进工具面（agent_evolving/tools）
// 以本包 ToolOutput 为统一返回契约；D-15.21-4 的 map 暂代形态随 15.24b 回收。
//
// 文件目录：
//
//	tools/
//	├── doc.go              # 包文档
//	└── base_tool.go       # ToolOutput 三字段契约 + RenderFields 渲染
//
// 对应 Python 代码：openjiuwen/harness/tools/base_tool.py
package tools
