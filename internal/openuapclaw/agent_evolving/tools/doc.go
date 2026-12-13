// Package tools 提供 agent 演进工具面（主 agent 六工具 + 审查子 agent 五只读工具）。
//
// Python 真相源：openjiuwen/agent_evolving/tools/{base,skill,review}.py。
// 公共行为（BaseEvolutionTool）承载 ToolOutput 转换、失败渲染与
// __mapped_content 注入（Go 侧 render_for_llm 等价通道，先例 D-15.16-b8）。
//
// 文件目录：
//
//	tools/
//	├── doc.go    # 包文档
//	├── base.go   # BaseEvolutionTool 公共行为
//	├── skill.go  # 主 agent 六工具（create_main_evolution_tools）
//	└── review.go # 审查子 agent 五只读工具（create_evolution_review_tools）
//
// 对应 Python 代码：openjiuwen/agent_evolving/tools/
package tools
