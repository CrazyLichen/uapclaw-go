// Package store Front Control 的项目磁盘查询层（只读）。
//
// Phase 1 Control 只拥有轻量项目读（list/info/sessions）；
// create/rename/pin/remove/restore 与全部 git 操作在执行平面
// （server/handle_project*.go 与 runtime/session/project_git.go，27.6 已交付）。
//
// 文件目录：
//
//	store/
//	├── doc.go             # 包文档
//	├── cron_session.go    # cron 会话目录名匹配（对齐 common/cron_session.py）
//	├── project_queries.go # 项目列表/详情/会话查询（对齐 project_queries.py）
//	└── session_info.go    # SessionInfo 投影与全量元数据收集（对齐 session_info.py）
//
// 项目存储（projects.json 读写）统一由 runtime/session/project_store.go 提供，
// 本包只做只读查询并委托该 store。
//
// 对应 Python 代码：jiuwenswarm/server/control/store/（project_queries.py）
// 及 jiuwenswarm/server/runtime/session/（session_info.py）。
package store
