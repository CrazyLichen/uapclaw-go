// Package trajectory 回答 trajectory.* 读请求，直查本机轨迹存储。
//
// 文件目录：
//
//	trajectory/
//	├── doc.go    # 包文档
//	└── host.go  # TrajectoryHost：查询分发、zip 导出、blob 分块搬运
//
// 对应 Python 代码：jiuwenswarm/server/trajectory/host.py
package trajectory
