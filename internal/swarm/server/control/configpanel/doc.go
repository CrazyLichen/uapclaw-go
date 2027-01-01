// Package configpanel 配置面板写入层与 zen 免费模型缓存。
//
// 对齐上游「写/校验 RPC 下沉共享层」的形状：Gateway 只转发，写入、模型校验、
// 变更记账、agent 重载通知全部在本包（Runtime 侧）执行；真相源是磁盘
// config.yaml 与 .env。zen 缓存条目仅驻内存、不落盘。
//
// 文件目录：
//
//	configpanel/
//	├── doc.go                  # 包文档
//	├── adapter.go              # ConfigAdapter 方法分派表（对齐 config_adapter.py）
//	├── config_set_handlers.go  # 写链：ChangeSet/env+yaml 写盘/重载通知
//	├── models_handlers.go      # 模型读写：validate/list+zen 追加/replace_all
//	├── opencode_zen.go         # Zen 免费模型内存缓存
//	├── coerce_helpers.go       # 对齐 Python coerce_config_panel_value 内联的 int/float 转换语义
//	├── config_env_map_write.go # configSetEnvMap 写侧参数→env 键映射（Python: config_panel/config_set_handlers.
//	├── set_methods.go          # 分支 + update_preferred_language_in_config：仅接受 zh/en，写 preferred_language）
//	├── yaml_helpers.go         # 对齐 Python common/config.py 的 load_yaml_round_trip/_set_config_path 与
//	└── zhipu_free_models.go    # zhipu_free_models 内置智谱免费模型域（用户拍板 2026-12-06）
//
// 对应 Python 代码：jiuwenswarm/common/config_panel/{config_set_handlers.py,
// models_handlers.py} · jiuwenswarm/server/runtime/{gateway_adapter/config_adapter.py,
// opencode_zen.py}
package configpanel
