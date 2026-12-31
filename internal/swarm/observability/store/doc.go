// Package store 提供轨迹归档 v2 的 SQLite 存储：无损保存 Agent OTLP 记录并支撑读查询。
//
// 一比一对齐 Python jiuwenswarm/observability/store.py（3299 行）。单写者连接
// 保留原始字节；retention_days=0 关闭过期清理。内容寻址哈希链（trajectory_sequences）
// 对每段大对象只存一份；分页退役后的 derived 状态留在 checkpoint 表。
//
// 文件目录：
//
//	store/
//	├── doc.go             # 包文档
//	├── store.go           # TrajectoryStore：DDL/初始化/写入主链/超期清理/epoch
//	├── retention.go       # 分页保留 checkpoint 契约
//	├── models.go          # 写入载荷与 raw_sha256
//	├── sink.go            # TrajectoryRecordSink 消费者
//	├── session_delete.go# 删除三段式钩子
//	├── reader.go          # AsyncTrajectoryReader 读面
//	├── gateway_hints.go   # 已提交轨迹修订提示的进程间投递
//	└── otlp_payload.go    # OTLP 载荷的读取方式与投影门槛
//
// 对应 Python 代码：jiuwenswarm/observability/{store,retention,models,sink,session_delete}.py
package store
