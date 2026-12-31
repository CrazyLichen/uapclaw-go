// Package skill 提供 AgentServer 侧的技能管理器（SkillManager），
// 负责技能的加载、安装、卸载、marketplace 操作、SkillNet/ClawHub/TeamSkillsHub 交互，
// 以及技能状态文件 skills_state.json 的读写与查询。
// SkillManager 对应 Python jiuwenswarm/server/runtime/skill/skill_manager.py，
// 为独立实现（不内嵌 agentcore SkillManager），通过 handler 方法
// 处理 skills.* 和 plugins.* 请求。
// state_utils 提供纯函数式的状态查询能力，可被 skill_manager 内部使用，
// 也可被其他模块直接引用，避免循环依赖。
// skill_routes 定义 skills.* 和 plugins.* 的 ReqMethod → handler 方法名路由映射，
// 以及 NeedsRebuild 判断逻辑。
// 文件目录：
//
//	skill/
//	├── doc.go                      # 包文档
//	├── state_utils.go              # 纯函数式状态查询（GetStateFile/NormalizeSkillConfigs 等）
//	├── skill_manager.go            # SkillManager 核心结构体与 handler 方法（含 ClawHub/TeamSkillsHub 全套）
//	├── skill_routes.go             # ReqMethod → handler 路由映射 + NeedsRebuild
//	├── skill_type.go               # 技能类型识别（skillpack/swarm_skill/multimodal_skill/skill）
//	├── archive_store.go            # .archive/versions 版本库索引/副本/checksum
//	├── skill_files.go              # 工作副本文件树与安全预览
//	├── skill_error.go              # 技能 RPC 错误类型与错误码
//	├── skill_install.go            # SkillPack 安装/恢复/导入校验与文件/版本 handler 辅助
//	├── remote_import.go            # 远程 URL 下载技能归档（ZIP/tar.gz）+ SHA256 校验 + 解压导入
//	├── git_ops.go                  # git clone/pull/rev-parse 操作
//	├── plugin_yaml.go              # plugin.yaml 解析、技能包 ZIP 安装、README 提取
//	├── agent_data.go               # agent-data.json 索引文件生成与刷新
//	├── proxy_context.go            # SkillNet 代理环境变量上下文
//	├── safe_rmtree.go              # 安全删除目录（带重试和 Windows 权限修复）
//	├── skillpack/                  # SkillPack 解析/校验/容器成员/投影叶子子包
//	│	├── doc.go                      # 子包文档
//	│	└── skillpack.go                # 标准包与容器型 SkillPack 全部实现
//	└── skilldev/                   # 技能开发子包（SkillDev 服务、Schema、Store、Workspace 等）
//	    ├── doc.go                      # 子包文档
//	    ├── schema.go                   # 技能开发 Schema 定义
//	    ├── deps.go                     # 依赖管理
//	    ├── store.go                    # 技能开发 Store
//	    ├── workspace.go                # 工作区管理
//	    ├── context.go                  # 上下文管理
//	    ├── pipeline.go                 # 技能开发 Pipeline
//	    ├── service.go                  # 技能开发 Service
//	    └── skill_retrieval_handlers.go # 对齐 skill_manager.py:1874-2244 的检索五 handler
//
// 对应 Python 代码：
//   - jiuwenswarm/server/runtime/skill/skilldev/state_utils.py → state_utils.go
//   - jiuwenswarm/server/runtime/skill/skill_manager.py → skill_manager.go
//   - jiuwenswarm/server/runtime/agent_adapter/interface.py (_SKILL_ROUTES/_PLUGIN_ROUTES) → skill_routes.go
package skill
