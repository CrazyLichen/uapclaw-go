// Package interfaces 提供 Symphony 算法层的最小抽象边界
// （对齐 openjiuwen/symphony/interfaces/，135 行）。
//
// CapabilityProvider 供 16.11 工具暴露三模式上报能力清单；SkillGraphUpdater
// 供 16.2/16.9 在技能资产变更后原子发布；SymphonyLLM 供 16.5/16.9 的（16.3 审查拍板：matcher 直持 core Model 具体类型，对齐 Python ontology.py；本 Protocol 首消费方待 16.5）
// LLM 阶段注入（core Model 适配器 ⤵️首个真消费批，spec 2026-12-24-16.1 §4）。
//
// 文件目录：
//
//	interfaces/
//	├── doc.go          # 包文档
//	├── capability.go   # 能力清单提供方协议（capability.py 34 行）
//	├── graph.go        # 图谱变更集成协议（graph.py 48 行）
//	└── llm.go         # 最小 LLM 边界（llm.py 37 行）
//
// 对应 Python 代码：openjiuwen/symphony/interfaces/
package interfaces
