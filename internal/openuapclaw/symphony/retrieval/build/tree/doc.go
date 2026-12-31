// Package tree 提供 Symphony 技能 taxonomy 建树引擎（LLM 聚类建树）。
//
// 对齐 openjiuwen/symphony/retrieval/build/tree/（16.4 遗留批一，spec
// docs/superpowers/specs/2026-12-13-symphony-16.4-taxonomy-legacy-design.md）。
// TreeBuilder 由四个 mixin（runtime/expansion_repair/equivalence/adapters）组成
// Go 嵌入结构体组合（偏差 D-L1）；LLM 调用经 TreeLLMRuntime 直连 OpenAI 兼容
// 客户端（拍板方案 A，不穿 core 层）；one_shot 路径走 core ModelClientConfig
// （与 Python 一致）。
//
// 文件目录：
//
//	tree/
//	├── doc.go              # 包文档
//	├── json_parser.go      # LLM 响应 JSON 提取
//	├── shared.go           # console 与通用术语表
//	├── types.go            # ChildGroup/QueuedNode
//	├── search_models.go    # SearchStep/MultiLevelSearchResult
//	├── schema.go           # TreeNode/Skill/TreeManagerConfig 类型中枢
//	├── root_categories.go  # 固定根类目
//	├── presets.go          # 预设树模板
//	├── preset_writer.go    # 预设写出
//	├── llm_runtime.go      # TreeLLMRuntime（重试/批量估算/extra_body）
//	├── openai_client.go    # OpenAI 兼容直连客户端（落地件，非 PY 对应）
//	├── grouping.go         # 分组聚类
//	├── prompts.go          # 提示词库（indexing.yaml 八模板）
//	├── pyutil.go           # dict/str/format 助手
//	├── expansion.go        # 子树展开引擎
//	├── expansion_repair.go # 展开+修复 mixin
//	├── repair.go           # 树修复引擎
//	├── equivalence.go      # 等价分组
//	├── one_shot.go         # 单轮建树
//	├── context.go          # 构建上下文与状态
//	├── runtime.go          # 主 mixin
//	├── adapters.go         # 适配 mixin
//	├── builder.go          # TreeBuilder 主类与 Build/BuildTree 入口
//	├── visualizer.go       # 树 HTML 可视化（D-S1 落码无消费）
//	└── pystr.go            # 本文件为 Python 内建 str 方法在 Go 侧的语义等价助手（语言层偏差 D-L1 伴生件）
//
// 对应 Python 代码：openjiuwen/symphony/retrieval/build/tree/
package tree
