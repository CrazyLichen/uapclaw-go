// Package offlinememory 提供 L2/L3 离线协作记忆文件库与反思逻辑。
//
// 本包对齐 Python `openjiuwen/extensions/context_evolver/offline_memory/`，
// 当前无生产在线消费方（偏差 D-24.4-8）。文件目录：
//
//	offline_memory/
//	├── doc.go             # 包文档
//	├── bank_io.go         # 文件系统原语（文本/YAML/JSONL/JSON/ledger）与 merge_profile
//	├── role_normalizer.go # 成员角色归类（predefined/dynamic taxonomy）
//	├── prompts.go         # L2/L3 反思提示词原文与构建函数
//	├── l2.go              # L2 成对协作反思 ReflectPair
//	└── l3.go              # L3 团队结构 playbook 反思（propose/apply/deprecation/merge）
//
// 对应 Python 代码：openjiuwen/extensions/context_evolver/offline_memory/
package offlinememory
