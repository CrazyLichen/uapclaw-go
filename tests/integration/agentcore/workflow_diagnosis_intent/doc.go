// Package workflow_diagnosis_intent 提供 31.3 IntentNode 全链集成测试：
// 真实 Workflow 图编排 + pregel 引擎 + NodeSession/interaction 中断 + checkpoint
// 恢复重放链。覆盖（用户要求 2026-11-30）：
//  1. 中断可感知——Invoke 首跑返回 INPUT_REQUIRED + __interaction__ 帧，
//     卡 options 为 [{label, description}] converter 契约形态；
//  2. 回复可重放运行——InteractiveInput（Update 按节点 ID）二次 Invoke 恢复，
//     点卡 map 形态与文本直答 string 形态双链均就绪并流转到下游 End 节点
//     （跨节点 io_state 流转实证）；
//  3. 轮数超限放行链。
//
// 对应 spec：docs/superpowers/specs/2026-11-29-domain31-31.3-intent-node-design.md §6
package workflow_diagnosis_intent
