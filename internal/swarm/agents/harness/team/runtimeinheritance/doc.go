// Package runtimeinheritance 提供 team_runtime_inheritance.py 中被 swarm
// config_specs 消费的两个纯配置函数。层级说明（偏差 D-15.16-e10 ④）：
// Python 的 team_runtime_inheritance.py 是 harness/team 层独立文件；Go 既有
// team 包因 team_manager_spec 反向依赖 swarm 包形成环，故将本批消费的两个
// 自包含符号抽到本包消环；该文件的其余符号仍留在 Go harness/team 包
// （既有漂移，随此偏差登记）。
//
// 文件目录：
//
//	runtimeinheritance/
//	├── doc.go                 # 包文档
//	└── runtimeinheritance.go  # GetContextEngineEnabled/ResolveModelConfig 两函数
//
// 对应 Python 代码：jiuwenswarm/agents/harness/team/team_runtime_inheritance.py
// （get_context_engine_enabled :525-537 / resolve_model_config :395-448）
package runtimeinheritance
