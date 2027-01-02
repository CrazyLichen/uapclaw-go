// Package session 提供会话管理的核心功能，包括历史持久化、元数据管理、任务队列和重命名。
// 本包对齐 Python jiuwenswarm/server/runtime/session/ 包的同包结构，
// 使 session_history 和 session_metadata 可以互引，消除跨包依赖。
// 文件目录：
//
//	session/
//	├── doc.go                      # 包文档
//	├── session_utils.go            # 通用辅助函数（AutoTitle / SerializeValue / deepCopyMap / derefStr / currentTimestamp / MakeSessionID / NormalizeSessionID）
//	├── session_history.go          # 会话历史持久化（history.json 读写 + team 过滤 + 元数据联动）
//	├── history_cursor.go           # history cursor 快照协议读取层（游标编解码/JSONL 倒扫/快照幂等）
//	├── session_metadata.go         # 会话元数据管理（metadata.json 读写 + delivery context + 异步队列）
//	├── session_request_metadata.go # 请求级参数 → 会话级元数据同步（字段语义：首次锁定/显式覆盖）
//	├── session_rename.go           # 会话重命名三种语义
//	├── session_startup.go          # 启动清理 + 分页查询
//	├── session_manager.go          # 会话任务队列（同会话串行 LIFO、跨会话并发）+ GetSessionID
//	├── session_token_usage.go      # 产品会话 token 用量持久台账（request_id 幂等 + main/others 归类）
//	├── session_token_usage_test.go # 台账单测
//	├── history_cursor_unix.go     # fileIdentity 平台实现：Unix 取 syscall.Stat_t 的 Dev/Ino
//	├── history_cursor_windows.go  # fileIdentity 平台实现：Windows 无标准 dev/ino → 恒 0，
//	├── session_pin.go             # pinnedItem 收集态（对齐 Python pinned_list 元组）
//	├── work_mode.go               # 工作模式常量/归一/请求解析/旧项目兜底（对齐 gateway/common/work_mode.py + server/runtime/session/work_mode.py）
//	├── project_store.go           # projects.json 文件锁/原子写/缓存/CRUD/TUI 项目解析（对齐 project_store.py）
//	├── project_store_lock_unix.go # 项目文件锁 Unix flock 与父目录 fsync
//	├── project_store_lock_windows.go # 项目文件锁 Windows LockFileEx
//	└── project_git.go             # 项目 Git 探测/状态/初始化与操作服务（对齐 project_git.py）
//
// 对应 Python 代码：jiuwenswarm/server/runtime/session/
package session
