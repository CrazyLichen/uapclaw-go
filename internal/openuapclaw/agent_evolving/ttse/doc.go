// Package ttse 实现 Two-Track Self-Evolution（TTSE）经验引擎内核。
//
// 本包按 Python openjiuwen/agent_evolving/ttse/ 一比一移植：维护跨会话
// 共享的 FACT/TIP 经验库、BM25 + 本地 Chroma 语义检索、逐步诱导、
// 失败归因淘汰与 Auto-dream 维护。
//
// 文件目录：
//
//	ttse/
//	├── doc.go                # 包文档
//	├── config.go             # TTSEConfig 配置与 consult 模式归一
//	├── categories.go         # 闭集业务类目表与归一
//	├── render.go             # FACT/TIP 提示词渲染与 guidance 文案
//	├── tip_parse.go          # TIP 形态解析（When <cond>: use <cap> to <action>）
//	├── trajectory_adapter.go # 消息适配：工具调用计数/写路径/末回复/轨迹文本
//	├── induce_context.go     # 诱导证据组装与 bank 文本截断
//	├── prompts.go            # 诱导/blame/synthesize/判分/去重提示词模板
//	├── capabilities.go       # 实时能力枚举与 BASIC_TOOLS 退化
//	├── catalog.go            # CATALOG.md/index.json/by_cat 目录投影
//	├── classify.go           # 新规则闭集类目归属
//	├── consult.go            # ttse_consult 参数校验/检索/渲染
//	├── induction.go          # induce/blame/synthesize/dedup LLM 调用与解析
//	├── success.go            # 任务结果判分（显式分/信号/门限/Judge）
//	├── stores.go             # 共享 JSON 经验库、去重、时钟与分类回写
//	├── index.go              # BM25/本地 Chroma 语义索引与 consult 检索编排
//	└── dream.go              # Auto-dream 状态/解析/prune/merge/purge 与 pass 编排
//
// 对应 Python 代码：openjiuwen/agent_evolving/ttse/
package ttse
