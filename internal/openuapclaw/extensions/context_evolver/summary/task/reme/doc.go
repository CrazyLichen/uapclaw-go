// Package reme 提供 ReMe 算法的记忆总结操作。
// ReMe 总结管线：TrajectoryPreprocessOp（轨迹预处理）→ SuccessExtractionOp（成功经验提取）
// → FailureExtractionOp（失败经验提取）→ ComparativeExtractionOp（对比经验提取）
// → ComparativeAllExtractionOp（全量对比提取）→ MemoryValidationOp（记忆验证）
// → MemoryDeduplicationOp（去重）→ UpdateVectorStoreOp（更新向量库）→ PersistMemoryOp（持久化）。
// 所有操作通过 SequentialOp 顺序组合，从轨迹中蒸馏经验知识并持久化。
// 文件目录：
//
//	task/reme/
//	├── doc.go       # 包文档
//	├── update.go    # 9 个总结 Op 实现
//	├── prompt.go    # 5 个提取/验证提示词
//	└── utils.go     # ParseJSONExperienceResponse + CalculateCosineSimilarity
//
// 已知偏差：
//   - MemoryDeduplicationOp 取已有记忆用 vectorStore.GetAll（无限量），Python 用
//     async_search(假向量, top_k=1000) 最多取 1000 条。Go 会在 >1000 条时检出
//     Python 漏检的重复记忆，属有意保留的正确性优势，不追上界。
//   - 抽取类 Op（Success/Failure）LLM 失败返回 error 终止（对齐 Python 无 try/except）；
//     Comparative/ComparativeAll 同。
//
// 对应 Python 代码：openjiuwen/extensions/context_evolver/summary/task/reme/
package reme
