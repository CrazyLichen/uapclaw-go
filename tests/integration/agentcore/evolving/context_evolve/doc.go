//go:build integration

// Package contextevolve 提供 24.4 ContextEvolution/Metis 确定性跨子系统集成测试。
//
// 本目录聚焦真实 DeepAgent 生命周期 + MetisContextEvolveRail + trajectory + Store
// 的端到端链路，LLM 边界使用 MockModelClient（不访问网络）。
// 真实 LLM 用例位于 tests/integration/real_llm/ 与 tests/integration/swarm/server/context_evolve/。
package contextevolve
