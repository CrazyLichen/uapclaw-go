// Package utils 提供 AgentServer 工具函数。
// 包含流式 chunk 解析、请求参数提取、turn-based diff 查询等功能。
// Python: jiuwenswarm/server/utils/
//
// 文件目录：
//
//	utils/
//	├── doc.go            # 包文档
//	├── stream_utils.go   # ParseStreamChunk + UsageAccumulator + InteractionConverterFunc + 10 helper 纯函数
//	├── todo_snapshot.go  # LoadTodoSnapshotForFrontend（history.get 首屏 todo.updated 快照）
//	├── payload_bridge.go # PayloadToMap/PayloadToMapChecked/PayloadsToMaps + 递归摊平 helper
//	├── utils.go          # GetChatID + IsTeamParams
//	├── diff_service.go   # DiffService + GetTurnDiffs/GetFilesToRestore + 12 helper
//	├── diff_status_service.go # DiffStatusService：工作区/turn diff 聚合 + 额外历史根 + 事件 payload helper
//
// 对应 Python 代码：jiuwenswarm/server/utils/
package utils
