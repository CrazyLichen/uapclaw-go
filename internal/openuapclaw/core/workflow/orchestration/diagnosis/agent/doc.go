// Package agent 诊断工作流兜底诊断节点（31.6 AgentNode）。
//
// AgentNode 是诊断流水线唯一的兜底产出路径：双库检索均无法给出方案时，
// 由挂诊断 skill 的 DeepAgent（harness 工厂完整装配，与普通会话同管线）
// 读附件日志原文 + LLM 推理产出排查结论；结论经 DeepAgent 原生流帧
// （delta/answer/tool/reasoning）零加工透传外发，answer 帧 = 结论整段，
// 节点收口将结论写入 DiagnosisState.Conclusion 并路由 ConfirmNode 确认。
//
// 依赖注入面（与 kbsearch QueryRewriteFunc 注入同构——装配侧组装）：
//   - BuildAgent：DeepAgent 构造（生产=harness.CreateDeepAgent 装配；
//     测试=stub 模型客户端 + 真 harness 工厂，真实链纪律）
//   - BuildInputs：首轮 inputs 装配（生产=server 侧复用 BuildUserPrompt
//     原函数 + 文档附件元数据 + 多模态图片；测试=fake）
//
// 文件目录：
//
//	agent/
//	├── doc.go        # 包文档
//	├── agent_node.go # AgentNode 四步执行体
//	└── inputs.go     # AgentInputs 装配注册用 inputsSchema（state.Transformer 轨——confirm inputs.go
//
// 对应 Python 代码：无（Go 侧 31.6 新增域件，spec 2026-12-05 §2/§3）。
package agent
