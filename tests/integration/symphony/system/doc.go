//go:build integration

// Package symphonysystem 16.12 系统级测试矩阵。
//
// 覆盖五个确定性真实链场景：图谱构建（含坏技能隔离）、增量等价于全量、
// 检索质量基线、编排产物断言、HITL 多轮往返。测试使用真实临时目录/真实服务，
// 仅 LLM 协议端与进程边界允许 fake。
//
// 文件目录：
//
//	system/
//	├── doc.go                            # 包文档
//	├── system_helpers_test.go            # fixture/真实服务装配/规范化对比助手
//	├── build_isolation_suite_test.go     # 场景 1：图谱构建 + 坏技能隔离
//	├── incremental_equiv_suite_test.go   # 场景 2：增量等价于全量
//	├── retrieval_baseline_suite_test.go  # 场景 3：确定性检索质量基线
//	├── planned_graph_suite_test.go       # 场景 4：编排产物断言
//	└── hitl_roundtrip_suite_test.go      # 场景 5：HITL 多轮往返
//
// 对应 Python 代码：openjiuwen/symphony/** 与 jiuwenswarm/runtime/symphony/**。
package symphonysystem
