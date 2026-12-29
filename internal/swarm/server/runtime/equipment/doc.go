// Package equipment 提供设备（extension package）本地管理半区：本地包目录
// 扫描、建包/导入/卸载、卡片与文件预览、安装状态持久化。
//
// 本包是 Python extension_package_manager.py 的 15.18a 切片 + 2026-11-27
// 回收批产物：本地管理半区并入本包各文件；Hub 市场/下载/安装半区按用户
// 裁决整体不移植——偏差 D-1/D-2，install 返回 MARKET_UNAVAILABLE，回收条件：
// 接入市场服务时按 Python hub_asset_port 补。
//
// 偏差（登记 D-18-a-4）：Python 切片函数位于 server/runtime 包内，Go 侧因
// runtime 包反向依赖 adapter（image_modality_warmup）构成 import cycle，
// 下沉为叶子子包 equipment。
//
// 文件目录：
//
//	equipment/
//	├── doc.go               # 包文档
//	├── equipment_slice.go   # 切片总注记 + kind 常量/provider 闭集（extension_package_manager.py）
//	├── package_dirs.go      # builtin/local 包目录扫描 + 冲突错误
//	├── local_mgmt.go        # 本地建包（agent_template/agent_group/plugin）+ 专有错误
//	├── import_package.go    # zip/tar.gz 包导入与安装规格
//	├── install_state.go     # marketplace.json 安装状态记录（hub_install_state）
//	├── cards.go             # 模板/分组列表卡与卡片构建（读路径）
//	├── cards_helpers.go     # 卡片构建助手（localized wire/预览扩展名等）
//	├── show.go              # 模板/分组详情卡查询
//	├── files.go             # 包内文件树与预览（含敏感键脱敏）
//	├── form_params.go       # 表单参数校验助手
//	├── uninstall_notice.go  # 卸载 + connector 通知载荷
//	├── plugin_resolve.go    # 插件包目录解析与安装状态查询
//	└── unload_live.go       # 运行会话设备卸载宿主缝
//
// 对应 Python 代码：jiuwenswarm/server/runtime/extension_package_manager.py（15.18a 切片）
package equipment
