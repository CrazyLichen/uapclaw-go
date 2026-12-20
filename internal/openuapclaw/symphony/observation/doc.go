// Package observation 提供 Symphony 观测域的稳定边身份与静态图谱校验助手。
//
// 本包为 16.6a 批一前置件：仅落地 observation/identity.py 中无 contracts
// 依赖的部分（POINT_EDGE_IDENTITY_SCHEMA 常量为 planning/runtime.go 的硬依赖；
// EdgeIdentity/StaticGraphIndex 为 16.8 经验侧消费面）。依赖 contracts.py
// 真身类型的 EdgeIdentityFromObservation 及 contracts/service/store 主体
// ⤴️16.10 与观测桩回收同批落地（勘误 D-16.6a-6）。
//
// 文件目录：
//
//	observation/
//	├── doc.go           # 包文档
//	└── identity.go     # 稳定边身份与静态图谱索引（identity.py 部分移植）
//
// 对应 Python 代码：openjiuwen/symphony/observation/identity.py（部分）·
// 其余（contracts/service/store）⤴️16.10。
package observation
