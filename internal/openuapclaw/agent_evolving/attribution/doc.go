// Package attribution 提供三阶段归因管线（任务解析→信号诊断→归因）的纯数据与编排层。
//
// 管线定位：会话外后置离线分析——诊断请求触发后，从轨迹归档库取快照，
// 拍平为节点池，依次执行任务解析（规则文件提取 + 单次伪 agent LLM 调用）、
// 信号诊断（关键词规则或 JEV + 可选 Reward 交付物评审）、归因（一个带
// 十类字段窗口工具的 deep agent），产出结构化归因结论写回演化台账。
// 本包只承载纯数据与编排；运行时装配与持久化属于宿主（diagnosis 适配层）。
//
// 文件目录：
//
//	attribution/
//	├── doc.go             # 包文档
//	├── model.go           # 三阶段管线不可变值对象（DiagnosticSignal/RewardOverall 等）
//	├── language.go        # 输出语言指令（所有阶段 prompt 共享）
//	├── closure.go         # 收口判定（check 工具与 run loop 共用一份）
//	├── events.go          # 单调用 LLM 状态事件（task parse / keyword Jev 共享）
//	├── nodes.go           # 轨迹节点池与字段窗口渲染（Task 2）
//	├── snapshot.go        # 快照→节点池拍平（Task 3）
//	├── jev.go             # JEV System One 决策客户端（Task 4）
//	├── keyword_detect.go  # 规则 + JEV 信号检测（Task 5）
//	├── task_parse.go      # 任务解析（Task 6）
//	├── skill_inventory.go # 技能使用清单（Task 7）
//	├── tools.go           # 字段窗口工具族与 NodeBackedRuntime（Task 8）
//	├── agent.go           # attribution agent 装配（Task 9）
//	├── run.go             # 三阶段编排（Task 11）
//	├── reward_stage/      # Fast Reward 子包（Task 10）
//	├── prompts.go         # promptFS 内嵌双语 prompt 资源（D-22.10-4：Python 按路径读 → //go:embed）
//	├── reward_adapter.go  # requirementTier/challengeTier 判定状态 → 档位映射（reward_adapter.py:29-30）
//	├── reward_agent.go    # LoadRewardPrompt 读取 Reward agent prompt（reward_agent.py:40）
//	└── reward_schema.go   # SchemaVersion Reward 提交的线协议版本（reward_schema.py:20）
//
// 对应 Python 代码：openjiuwen/agent_evolving/attribution/
package attribution
