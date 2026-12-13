// Package prompts 提供 Symphony 检索提示词集中加载（env 可覆盖目录）。
//
// 对齐 openjiuwen/symphony/retrieval/common/prompts/__init__.py（133 行）：
// SYMPHONY_PROMPT_DIR 覆盖目录 → 内置 go:embed 资源两级查找；yaml 装载缓存
// 对齐 lru_cache(maxsize=8)（偏差：Python lru_cache → Go map+RWMutex 缓存 +
// ClearCache 显式清空，登记于 16.4-taxonomy spec 补章）。
//
// 文件目录：
//
//	prompts/
//	├── doc.go                      # 包文档
//	├── prompts.go                  # GetPromptDir/LoadPromptYaml/GetPrompt
//	├── indexing.yaml               # 建树提示词（逐字节复制 Python）
//	├── retrieval_disclosure.yaml   # 检索披露提示词
//	└── agentic_retrieval.yaml     # Agentic 检索提示词
//
// 对应 Python 代码：openjiuwen/symphony/retrieval/common/prompts/
package prompts

import _ "embed"
