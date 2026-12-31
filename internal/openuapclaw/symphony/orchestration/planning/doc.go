// Package planning 提供 Symphony 能力编排的在线规划层（16.6a 批一）。
//
// 一比一移植 Python 真相源 openjiuwen/symphony/orchestration/planning/：
// fast 单发规划与 beam 双向束搜索两条路径，共用运行时边证据合并
// （RuntimeEdgeResolver）与计划组装（plan_builder）。上层入口为
// orchestration.OrchestrationService.Plan（16.6a 批一交付）。
//
// 文件目录：
//
//	planning/
//	├── doc.go            # 包文档
//	├── utils.go          # CAN_FEED 常量/skill_id 归一/边资格过滤（utils.py）
//	├── input_matching.go # 输入产出匹配助手（input_matching.py）
//	├── models.go         # ArtifactRef/PlanStep/OrchestrationPlan/SearchState（models.py）
//	├── plan_builder.go   # 搜索状态→计划组装/拓扑分层（plan_builder.py）
//	├── runtime.go        # RuntimeEdgeResolver 运行时边证据合并（runtime.py）
//	├── fast.go           # FastOneShotPlanner（fast.py）
//	├── beam.go           # BidirectionalBeamPlanner + BeamSearchGraph（beam.py）
//	├── artifacts_view.go # 规划层工件视图（偏差 D-16.6a-10：Python planning 与
//	└── fast_helpers.go   # fast 层语言边界助手（Python 内联形态的 Go 承载，无对应独立模块）
//
// 对应 Python 代码：openjiuwen/symphony/orchestration/planning/
package planning
