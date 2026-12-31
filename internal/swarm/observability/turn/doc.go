// Package turn 提供会话轨迹轮次身份（SessionTurnTracker）。
//
// 一次轨迹轮（turn）= 一个完整 ReAct 循环：循环启动时开启、循环吐出最终
// 文本答案时关闭。循环存活期间到达的用户输入不开新轮——HITL resume
// （ask_user / 权限 / 确认）回答的是 agent 自己提出的问题，循环从阻塞点
// 继续；steer 折入进行中的轮次。其余每个入站请求都开新轮，包括把用户
// 文本带进忙碌会话的请求（supplement 与 cancel 会放弃正在运行的循环再
// 运行新消息，被中断的循环永远到不了最终答案，后续消息自起新循环）。
//
// 因为 HITL resume 在新 trace 中运行，一个 turn 可能活得比开启它的 trace
// 更久。身份因此挂在 session 上而非任何一条 root span 上，
// uapclaw.turn.id 是下游把同一轮的多条 trace 拼回一起的锚。
//
// 文件目录：
//
//	turn/
//	├── doc.go   # 包文档
//	└── turn.go  # 轮次身份追踪（SessionTurnTracker 与 uapclaw.turn.id 锚点）
//
// 对应 Python 代码：jiuwenswarm/observability/turn.py。
package turn
