// Package demand 提供全局 trajectory span processor 单例面。
//
// 对齐 Python: openjiuwen/extensions/observability/demand.py:52-66。演进轨迹
// 采集与可观测性导出共用同一批 span，所有 runtime 必须挂同一个 processor
// 实例——第二个实例会重复每条轨迹。
// 独立子包规避 import cycle（trajectory 包引用 observability 的 semconv 常量；
// Python 以函数内局部 import 打破，Go 以子包等价，偏差 D-25.2b-10）。
//
// 文件目录：
//
//	demand/
//	├── doc.go     # 包文档
//	└── demand.go # GetTrajectorySpanProcessor 全局 span processor 单例
//
// 对应 Python 代码：openjiuwen/extensions/observability/demand.py
package demand
