// Package intent IntentNode 专属子包（诊断工作流节点子包化 2026-11-30）。
//
// 职责：图片识别 + 查询文本合成 + 组件归属三级漏斗 + 就绪判定（spec 31.3 §1-6）。
// 归并自治：漏斗与 MergeUserInput 为本包私有语义，其他节点不得引用
// （guidance/kbsearch 等跨包引用必须显式 import——架构决策的编译期约束）。
// 共享载体（DiagnosisState/NormalizeText/IsReady 等）从根包 diagnosis 引入。
//
// 文件目录：
//
//	intent/
//	├── doc.go                         # 包文档
//	├── intent_log.go                  # logComponent 常量（根包同名常量的子包副本）
//	├── intent_node.go                 # IntentNode 节点组件（挂起/恢复/轮数/固定模板中断卡/ExtractUserAnswer）
//	├── component_funnel.go            # 组件归属三级漏斗（别名/embedding 近邻/原型集合 max 聚合/MergeUserInput/漏斗③解析）
//	└── vision_extract.go              # VisionExtractor 视觉现象特征抽取（models.vision 直调+llmjson 修复链）
//
// 对应设计文档：docs/superpowers/specs/2026-11-29-domain31-31.3-intent-node-design.md
package intent
