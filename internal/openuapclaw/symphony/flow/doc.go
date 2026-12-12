// Package flow Symphony flow 数据模型与能力包渲染（经验配方、能力包与评审结论）。
//
// 归属说明：Python flow/{models.py,render.py} 按 16.1 spec 挂账随 16.3 原位落
// （纯模型/渲染无运行时依赖，16.8 经验沉淀引擎为其真消费方）。
//
// 文件目录：
//
//	flow/
//	├── doc.go     # 包文档
//	├── models.go  # ← flow/models.py（ExperienceRecipe/ReviewResult 等）
//	└── render.go  # ← flow/render.py（SkillAdapter/SkillPack 渲染，⤴️Task 12b）
//
// 对应 Python 代码：openjiuwen/symphony/flow/
package flow
