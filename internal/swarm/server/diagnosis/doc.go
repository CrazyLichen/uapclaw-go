// Package diagnosis 提供诊断服务的 Worker 侧装配（host）。
//
// host 把 DiagnosisService 钉进 AgentServer 运行时：会话元数据装载、轨迹读器、
// busy 探针、推送通道；并应答 diagnosis.* 六方法请求。
//
// 文件目录：
//
//	diagnosis/
//	├── doc.go                         # 包文档
//	├── host.go                        # DiagnosisHost：惰性装配 + diagnosis.* 分发
//	├── attribution_engine_assembly.go # ──────────────────────────── 结构体 ────────────────────────────
//	└── ttse_trigger.go                # logComponentTtse TTSE 触发器日志组件常量
//
// 对应 Python 代码：jiuwenswarm/server/diagnosis/host.py
package diagnosis
