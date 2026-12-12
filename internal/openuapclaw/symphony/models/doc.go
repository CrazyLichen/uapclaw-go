// Package models 提供 Symphony 全领域的公共数据契约（对齐 openjiuwen/symphony/models/）。
//
// 本包是技能图谱（16.2）、增量构建（16.3）、检索（16.5）、编排（16.6）、执行运行时（16.7）、
// 经验沉淀（16.8）、评估（16.9）各节的共用契约层。pydantic SymphonyModel 的声明式校验
// （frozen/extra=ignore/按字段名脱敏 validator）以「NewXxx 构造函数 + UnmarshalJSON 共用
// 私有 validate」双入口形态落（spec 2026-12-24-16.1 §3 方案 A）。
//
// 文件目录：
//
//	models/
//	├── doc.go              # 包文档
//	├── base.go            # SymphonyModel 基座语义：NonEmptyString/公共字段脱敏分派（_base.py 41 行）
//	├── redaction.go        # 敏感信息脱敏助手：名单/归一化/递归 JSON 脱敏（_redaction.py 151 行）
//	├── message_trace.go    # MessageTraceCall 与指纹身份协议（_message_trace.py 146 行）
//	├── normalization.go    # 归一化契约（normalization.py 49 行）
//	├── capability.go       # 能力清单契约：CapabilityIO/SemanticProfile/Descriptor/SourceSnapshot（capability.py 92 行）
//	├── evaluation.go       # 评估模型：4 枚举 + 12 模型类（evaluation.py 278 行）
//	├── fingerprint.go      # 能力指纹模型（fingerprint.py 198 行）
//	└── graph_mutation.go   # 图谱变更结果契约（D-16-1-a：Python 位于 orchestration/contracts.py:43）
//
// 对应 Python 代码：openjiuwen/symphony/models/
package models
