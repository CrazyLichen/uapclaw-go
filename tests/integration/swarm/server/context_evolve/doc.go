// Package context_evolve_test 提供 24.4 ContextEvolution/Metis 真实服务 WS E2E 测试。
//
// 拉起编译后的 uapclaw app 进程（真实服务）+ 真实 LLM，通过 WS 两轮 chat.send
// 验证 Metis 记忆落盘与检索路径；仅 OPENUAPCLAW_TEST_REAL_SERVICE=1 且 LLM_API_KEY
// 非空时运行。
package context_evolve_test
