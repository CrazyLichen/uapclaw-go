// Package webprocesse2e 提供「真实 uapclaw 进程 + Web WS」端到端集成用例。
//
// 与 tests/integration/swarm/web（进程内 AgentServer）互补：本目录的套件
// 构建真实 uapclaw 二进制、以 `uapclaw app` 拉起完整 Gateway+AgentServer
// 进程，前端视角经真实 WebSocket 连入（/ws，req/res/event 帧），验证跨进程
// 组装后才暴露的链路（进程环境装配、config.yaml 真实加载、WS 分发全链）。
//
// 文件目录：
//
//	webprocesse2e/
//	├── doc.go                        # 包文档
//	├── model_selection_ws_e2e_test.go # 会话模型选择真实进程 WS 端到端
//	└── nav_project_git_realllm_e2e_test.go # 27.6 真实服务+真实 LLM：项目控制面/会话导航/Git
package webprocesse2e
