// Package llmjson LLM 输出 JSON 的提取/解析/修复/Schema 校正共享单点。
//
// 收口自 query_rewriter/repair.go 通用部分（31.3 IntentNode 视觉抽取与漏斗③
// LLM 输出同需修复链，pythonsem 收口先例同款）。两层修复链：
// ExtractJSON 截取 → ParseLLMJSON（Unmarshal 失败走 json-repair 修复重试）→
// SchemaRepair（按 schema 期望类型 force 三兄弟校正 + 缺失默认值）。
//
// 文件目录：
//
//	llmjson/
//	├── doc.go           # 包文档
//	├── llmjson.go      # ExtractJSON/ParseLLMJSON/SchemaRepair/force 三兄弟
//	└── llmjson_test.go # 测试
//
// 对应 Python 代码：openjiuwen/core/retrieval/query_rewriter（_extract_json/
// _parse_llm_json/_schema_repair/_force_*）
package llmjson
