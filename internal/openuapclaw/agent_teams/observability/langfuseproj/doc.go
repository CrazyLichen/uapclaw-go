// Package langfuseproj 承载 Langfuse 投影的参数/配置契约类型。
// Python 无对应物（Go 侧依赖结构件）：exporters 包与父包 observability 都需要
// 引用这些类型，为避免 exporters 反向 import 父包（循环依赖），类型下沉本叶子包
// ——本包仅依赖 stdlib，供两个方向共同 import（偏差登记 spec D-22.2-3）。
//
// 文件目录：
//
//	langfuseproj/
//	└── doc.go           # 包文档 + 契约类型定义
//
// 对应 Python 代码：无（openjiuwen/extensions/observability/exporters/langfuse.py
// 的 LangfuseExporterConfig 在 Python 中与投影同文件，Go 因依赖方向拆出）。
package langfuseproj

// ──────────────────────────── 结构体 ────────────────────────────

// ExporterConfig 投影旋钮，与共享观测配置隔离。
// Python: exporters/langfuse.py:73 LangfuseExporterConfig
type ExporterConfig struct {
	// IngestionVersion Langfuse 摄取协议主版本；v4 经 x-langfuse-ingestion-version: 4 头选择
	IngestionVersion int
	// LegacyPromptProjection 额外发射废弃的 gen_ai.prompt.{i}.* / gen_ai.completion.{i}.* 属性（旧自建 Langfuse）
	LegacyPromptProjection bool
}

// ExporterParams langfuse 发运 exporter 的全部构造参数。
// Python: build_langfuse_span_exporter(config) 直取共享 config；Go 侧经父包
// ParseOTLPEndpoint 解析 endpoint 后以下列字段 + hostPort/urlPath/insecure 三值
// 传入 exporters.BuildLangfuseSpanExporter。
type ExporterParams struct {
	// PublicKey/SecretKey Basic auth 双 key（同时非空才生成 authorization 头）
	PublicKey string
	SecretKey string
	// IngestionVersion 摄取协议主版本（3/4）
	IngestionVersion int
	// LegacyPromptProjection legacy prompt 投影开关
	LegacyPromptProjection bool
}
