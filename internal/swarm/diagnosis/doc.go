// Package diagnosis 提供轨迹诊断（trajectory diagnosis）的数据契约、持久化、
// scope 修正读件与诊断服务主体。
//
// 用户在轨迹视图上选窗（subject + 时间区间），由 host 校验 scope 并调度
// DiagnosisEngine 对选中轨迹做归因分析，产出 findings/reward 并持久化为
// per-session JSON 记录；正式引擎（attribution 三阶段管线）归 22.10，本批
// 正式引擎为 attribution 三阶段管线（attribution_engine.go）；UnavailableEngine 为宿主工厂缺位兜底。
//
// 文件目录：
//
//	diagnosis/
//	├── doc.go            # 包文档
//	├── models.go         # 数据契约：枚举闭集、请求/记录/事件模型、错误码表
//	├── store.go          # per-session JSON 持久化（原子写、ordinal、interrupted 回写）
//	├── engine.go         # DiagnosisEngine Protocol + EngineInputs/Result/Event + 桩
//	├── snapshot.go       # 轨迹快照装载与 scope→SubjectRange 解析（ScopeIndex）
//	├── spans.go          # SpanFact 抽取与规则发现（scan_rules）
//	├── node_anchor.go    # node_id 锚点助手
//	├── service.go        # DiagnosisService 主体（单飞行/scope 修正/事件顺序化/过滤）
//	├── model_resolver.go # logComponentResolver 模型选型日志组件常量
//	└── ttse_evidence.go  # BuildTtseConversation 把窗口内一个主体的 span 投影成 TTSE 可学习的对话形态
//
// 对应 Python 代码：jiuwenswarm/diagnosis/
package diagnosis
