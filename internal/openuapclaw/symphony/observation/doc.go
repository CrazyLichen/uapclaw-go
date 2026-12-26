// Package observation 提供 Symphony 图谱演化观测域：执行图证据持久化、资格判定、
// 边权重与绑定状态投影、不可变 observation/merged revision 与安全回退（16.10）。
//
// 对齐 openjiuwen/symphony/observation/（5 文件 1,209 行）：
//   - contracts.go：枚举/11 契约模型 + 校验/脱敏/时区（contracts.py 1:1）
//   - identity.go：稳定边身份与静态图索引（identity.py 1:1；16.6a 部分 + 本批补全）
//   - store.go：EvidenceStore（SQLite 追加证据日志）+ RevisionStore（不可变 revision）；
//     固定载荷（NormalizedEvidence/EdgeStats/ObservationOverlay/RevisionPointer）带 json tag，
//     仅 overlay 对外边界保留 map[string]any
//   - service.go：GraphObservationService（submit/异步单 worker 聚合/快照/重投影/安全回退）
//
// Go-only 扩展（偏差 D-16.10-8）：evaluation_cases.go 提供评估轨迹 JSONL 存储
// （<graph_dir>/evolution/evaluation_cases.jsonl），供 rail prepared 输入投影的
// EvaluationCase 持久化与图谱构谱读取。
//
// 文件目录：
//
//	observation/
//	├── doc.go               # 包文档
//	├── filelock.go         # 文件锁获取/释放（flock 轮询，跨平台抽象）
//	├── filelock_unix.go    # unix flock 实现
//	├── filelock_windows.go # windows LockFileEx 实现
//	├── contracts.go        # 枚举/契约模型/校验（contracts.py 1:1）
//	├── identity.go         # 稳定边身份与静态图索引（identity.py 1:1）
//	├── store.go            # 证据日志 + 不可变 revision 存储（store.py 1:1）
//	├── service.go          # GraphObservationService（service.py 1:1）
//	└── evaluation_cases.go # Go-only 评估轨迹 JSONL 存储（D-16.10-8）
//
// 对应 Python 代码：openjiuwen/symphony/observation/
package observation
