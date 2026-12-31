// Package reward 给 Agent 交付的作品评分（22.10a 回填批）。
//
// 一次评分五步：出题（按任务描述与评测知识写判定维度，一次模型调用，与预取证
// 并行）→ 取证（临时沙盒副本中读文件/跑 Python 脚本/chromedp 操作网页并截图，
// 取证 DeepAgent ≤4 轮）→ 判定（逐条 met/partial/unmet/unknown）→ 计分（纯代码
// 规则，模型不打分）→ 总评（纯代码拼装）。本包只评分：不读轨迹、不给修改建议；
// 归因到步骤与演化判定由独立的 attribution 包完成，两包互不 import（对齐上游）。
//
// 对应 Python 代码：openjiuwen/agent_evolving/reward/（真相源
// /home/opensource/agent-core/openjiuwen/agent_evolving/reward/）。
//
// 文件目录：
//
//	reward/
//	├── doc.go              # 包文档
//	├── pipeline.go         # 五步编排主入口（pipeline.py）
//	├── evidence_agent.go   # 取证 DeepAgent（evidence_agent.py）
//	├── checks.go           # 检查工具 read/python 腿 + 常量（checks.py）
//	├── checks_browser.go   # 检查工具 browser 腿（chromedp，checks.py）
//	├── models.go           # config 载荷/Model 路由/语言上下文（models.py）
//	├── prompts.go          # prompt 组装（prompts.py）
//	├── rewardpack.go       # 包级组装面（rewardpack.py）
//	├── workspace.go        # 临时沙盒副本（workspace.py）
//	├── result.go           # 标准结果 JSON 组装（result.py）
//	├── scoring.go          # 纯代码计分（scoring.py）
//	├── progress.go         # 进度槽（progress.py）
//	├── guides.go           # 评测知识匹配（guides.py）
//	├── files.go            # clip/extract_text（files.py）
//	├── session.go          # 会话辅助（session.py）
//	├── config.go           # config_path/load_config（config.py）
//	├── options.go          # RewardOptions（options.py）
//	├── console.go          # 控制台呈现（console.py）
//	├── cli.go              # 批处理入口 RunCLI（__main__.py）
//	├── metrics/            # 评测知识资源（//go:embed）
//	└── config.example.json
package reward
