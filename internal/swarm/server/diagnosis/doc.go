// Package diagnosis 提供诊断服务的 Worker 侧装配、归因引擎装配与 TTSE 触发。
//
// host 把 DiagnosisService 钉进 AgentServer 运行时：会话元数据装载、轨迹读器、
// busy 探针、推送通道，并应答 diagnosis.* 六方法请求；归因引擎装配负责模型/收集器/
// 工具适配器与运行器工厂；ttse_trigger 把已诊断经验根因交给驻留 TTSERail 归纳。
//
// 文件目录：
//
//	diagnosis/
//	├── doc.go                              # 包文档
//	├── host.go                             # DiagnosisHost：惰性装配 + diagnosis.* 分发
//	├── attribution_engine_assembly.go      # 归因引擎/模型/收集器/工具适配器装配
//	└── ttse_trigger.go                     # 诊断触达 TTSE 归纳与后台任务登记
//
// 对应 Python 代码：
//   - jiuwenswarm/server/diagnosis/host.py（host.go）
//   - jiuwenswarm/server/diagnosis/ttse_trigger.py（ttse_trigger.go）
package diagnosis
