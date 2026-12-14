// Package skillretrieval 提供 Symphony 技能 taxonomy 构建 SDK 的应用适配薄壳。
//
// 本包把 Swarm 侧的 live Skill 记录、模型配置与产物路径投影到
// build/status/cancel 三面；discovery 本体仍归 discovery 包（对齐 Python
// 注释语义）。消费点（Python 同向）：toolkits._start_background_index_build
// （批三接线）、skill_manager._skill_taxonomy_runtime 三 handler、
// interface_deep 消息装配。
//
// 文件目录：
//
//	skill_retrieval/
//	├── doc.go        # 包文档
//	└── runtime.go   # SkillTaxonomyRuntime 绑定与 build/status/cancel 三面
//
// 对应 Python 代码：jiuwenswarm runtime/symphony/skill_retrieval/runtime.py
package skillretrieval
