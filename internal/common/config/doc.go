// Package config 提供 YAML 配置管理和热重载能力。
// 核心能力：
//   - 读写 config.yaml（基于 gopkg.in/yaml.v3）
//   - 环境变量解析（${VAR:-default} 语法），递归处理 map/slice
//   - 敏感字段自动解密（通过 DecryptFunc 钩子）
//   - 配置后处理（通过 NormalizeFunc 钩子）
//   - 基于 fsnotify 的配置文件热重载
//   - 配置迁移合并（DeepMerge/MigrateFromTemplate）
//   - 专用分段方法（Server/Logging/Workspace 等）
//   - 并发安全（sync.RWMutex）
//
// 文件目录：
//
//	config/
//	├── config.go                    # Config 核心结构体：New/Load/Save/Get/Set/Reload
//	├── roundtrip.go                 # round-trip 写回：SetRoundTrip（yaml.v3 Node 保注释）
//	├── envvar.go                    # 环境变量解析：ResolveEnvVars + DecryptFunc
//	├── normalize.go                 # 配置后处理：NormalizeConfig + ParseCustomHeaders
//	├── sections.go                  # 专用分段方法：Server/Logging/Workspace
//	├── merge.go                     # 配置迁移：DeepMerge/MigrateFromTemplate
//	├── default_models.go            # 默认模型列表：GetDefaultModels/InferIsDefault
//	├── values.go                    # 数值读取：Float/Int（兼容 YAML int 与 JSON float64）
//	├── context_window.go            # 上下文窗口 token 解析：ParsePositiveTokens
//	├── endpoint_profile.go          # 端点档位覆盖：GetEndpointProfileOverrides
//	├── permissions.go               # permissions 配置读写 11 函数（对齐 common/config.py L1199-1500）
//	├── agent_observability.go       # agent_observability 配置节读取
//	├── team_observability.go        # team_observability 配置节读取（16.11b）
//	├── doc.go                       # 包文档
//	├── testdata/                    # 测试数据
//	│   ├── config.yaml                  # 示例配置
//	│   ├── envvar_config.yaml           # 环境变量测试配置
//	│   └── template.yaml                # 模板配置
//	├── evolution.go                 # 对应 Python 代码：jiuwenswarm/common/config.py:317-337
//	├── mapvalue.go                  # Python 侧对应 dict 取值后 str() 断言失败的默认空串语义
//	├── models_decrypt.go            # 模型条目解密的公共入口
//	├── progressive.go               # progressive.go：渐进式工具暴露开关读取
//	├── rerank.go                    # GlobalEndpoint 全局检索端点配置（embedding/rerank 同构，spec 2026-12-05-domain31-31.5 §1.1）
//	├── subagent_runtime.go          # react.subagent_runtime.enabled 开关读取（jiuwenswarm/common/config.py:425-431）
//	├── symphony.go                  # symphony.go：Symphony 与演进开关解析
//	└── trajectory_store_settings.go # 一比一：解析 trajectory_ui 块且不改用户配置；诊断开关按 OR 拉起数据面
//
// 对应 Python 代码：jiuwenswarm/common/config.py
package config
