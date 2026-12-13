// Package strategy 路由策略。← intelli_router/strategy/ 包
//
// 策略从已通过可用性过滤的部署列表中选择一个部署；可用性过滤由 router
// 负责，state 是唯一事实源。
//
// 文件目录：
//
//	strategy/
//	├── doc.go               # 包文档
//	├── base_strategy.go    # Strategy 接口
//	├── ordered_failover.go # OrderedFailover 顺序故障转移
//	├── simple_shuffle.go   # SimpleShuffle 按权重随机选择
//	└── tag_filtered.go    # TagFiltered fallback-tag 过滤路由
//
// 对应 Python 代码：openjiuwen/core/foundation/llm/intelli_router/strategy/
package strategy
