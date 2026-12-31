// Package flow Symphony flow 数据模型与能力包渲染（经验配方、能力包与评审结论）。
//
// 归属说明：Python flow/{models.py,render.py} 按 16.1 spec 挂账随 16.3 原位落
// （纯模型/渲染无运行时依赖，16.8 经验沉淀引擎为其真消费方）。
//
// 文件目录：
//
//	flow/
//	├── doc.go        # 包文档
//	├── models.go     # ← flow/models.py（ExperienceRecipe/ReviewResult 等）
//	├── render.go     # ← flow/render.py（SkillAdapter/SkillPack 渲染）
//	├── privacy.go    # ← flow/privacy.py（蒸馏文本/包物料脱敏）
//	├── codegen.go    # ← flow/codegen.py（JGF→SwarmFlow 脚本生成）
//	├── store.go      # ← flow/store.py（FlowStore 持久化）
//	├── narrative.go# ← flow/narrative.py（LLM 叙事蒸馏）
//	├── distill.go    # ← flow/distill.py（执行图归一/聚合/蒸馏）
//	├── review.go     # ← flow/review.py（PackageReviewGate/LLM 审批代理）
//	├── packager.go   # ← flow/packager.py（CapabilityPackager 冻结）
//	└── engine.go     # ← flow/engine.py（SymphonyFlowEngine 主体）
//
// 对应 Python 代码：openjiuwen/symphony/flow/
package flow
