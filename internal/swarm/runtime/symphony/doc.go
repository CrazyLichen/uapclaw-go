// Package symphony 提供 jiuwenswarm runtime/symphony 包装层的 Go 移植
// （16.6a 批二）：SwarmSymphonyService 应用装配、graph 构建运行时、
// 请求级 LLM 配置、graph 运行态与 swarm↔core 配置适配。
//
// 文件目录（service.py/build.py 单文件按 Python 功能段拆分——偏差 新-c，
// 对照表可核）：
//
//	symphony/
//	├── doc.go                # 包文档
//	├── jsonfs.go             # JSON 文件读写（Python 各文件内联形态承载，spec D7）
//	├── graph_storage.go      # ← graph_storage.py（工件目录解析/存在性/build runs）
//	├── llm.go                # ← llm.py:27-325（LLMConfig/请求级绑定）
//	├── llm_usage.go          # ← llm.py:327-606（用量/probe/observer）
//	├── graph_state.go        # ← graph_state.py
//	├── adapter.go            # ← adapter.py（swarm↔core 适配）
//	├── build.go              # ← build.py:62-561（builder/状态/入口）
//	├── build_support.go      # ← build.py:562-872 + service.py 缓存/digest 段
//	├── service.go            # ← service.py:70-1246 主体段（16.8a 装配真身+notify 链）
//	├── service_candidates.go # ← service.py:94-1019 候选/flow 段（16.8a 真数据源）
//	├── service_install.go    # ← service.py:1027-1155 候选安装/回执持久化（16.11c）
//	├── experience.go         # ← experience.py:15-73（共享 BuildGraphEvolutionRail 构造器 +
//	│                          ParseRecipeReference 残余段）
//	├── service_web.go         # ← service.py web payload/build log 段
//	├── hexrand.go             # 临时文件随机源（uuid4().hex 语言层承载）
//	└── service_web_payload.go # Web 图谱载荷（一比一对齐 service.py:1280 _web_graph_payload）
//
// 16.8a：D-16.6a-b2-1 Flow 装配桩回收——createRuntime 双门控注入
// SymphonyFlowEngine（flow_dir=graph 父/flow）；SubmitEvolutionAndNotify
// 真链（恢复队列+候选推送 transport 接口注入缝——叶子包 adapter/evolution
// EvolutionPushTransport，偏差 D-16.8a-7 终态）；候选
// 数据源接 flow.ListCandidates；消费面 WS 注册已随 16.11a 接线（skills.experience.*/skills.graph.*）。
//
// 对应 Python 代码：jiuwenswarm/runtime/symphony/
package symphony
