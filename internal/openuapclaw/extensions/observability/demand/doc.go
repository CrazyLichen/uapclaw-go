// Package demand provider demand 引用计数协调（跨 runtime 共享 provider）。
//
// Python: extensions/observability/demand.py:130-200。OTel 每进程仅一个全局
// TracerProvider，初始化后其余为 no-op——多 runtime（单 agent / Team）进程里
// 谁先初始化谁赢，其余静默复用；因此任何 runtime 都不得在其他 runtime 仍
// 依赖时拆 provider。本层持有共享记账：每个 runtime 用前 acquire、关时
// release，最后一个 demand 消失才 shutdown。runtime 无关——runtime 专属的
// initializer 由调用方提供，拥有 runtime 的层（harness/observability 与
// agent_teams/observability）各自保有自己的生命周期。
//
// 独立包原因：父级 agent_teams/observability 不能 import 本包再到 trajectory
// （obs→demand→trajectory→obs 环），镜像 Python extensions 层位（偏差登记
// spec §4）。
//
// 文件目录：
//
//	demand/
//	├── doc.go     # 包文档
//	└── demand.go # Acquire/ReleaseObservabilityDemand 引用计数与共享配置
//
// 对应 Python 代码：openjiuwen/extensions/observability/demand.py
package demand
