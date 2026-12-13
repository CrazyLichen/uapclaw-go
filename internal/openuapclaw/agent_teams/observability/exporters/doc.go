// Package exporters 提供 exporter 侧投影适配器：span 变换包装器与 Langfuse 投影。
// Python: openjiuwen/extensions/observability/exporters/（transforming.py / langfuse.py）
//
// 文件目录：
//
//	exporters/
//	├── doc.go           # 包文档
//	├── transforming.go  # TransformingSpanExporter + CloneReadableSpan
//	└── langfuse.go     # Langfuse 七映射投影与 OTLP HTTP 发运
//
// 对应 Python 代码：openjiuwen/extensions/observability/exporters/
package exporters
