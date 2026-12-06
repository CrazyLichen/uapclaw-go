// Package prompts 诊断域 LLM 提示词模板统一管理（31.6b）。
//
// 四个模板（identity/completion/vision_extract/settle_extract）以 go:embed
// 随二进制发布；运行时可用 workspace 覆盖目录同名文件本地替换（loader.go）。
// 命名规范 <base>_zh.md（对齐 query_rewriter prompts 惯例）。
//
// 文件目录：
//
//	prompts/
//	├── doc.go                        # 包文档
//	├── embed.go                      # go:embed 嵌入
//	├── loader.go                     # 覆盖优先加载器
//	├── diagnosis_identity_zh.md      # AgentNode 身份提示词（spec 31.6b §4.2 定稿）
//	├── diagnosis_completion_zh.md    # QueryRewriter 诊断改写（自 query_rewriter 迁入）
//	├── vision_extract_zh.md          # 截图现象抽取（自 intent/vision_extract.go 迁出）
//	├── settle_extract_zh.md          # settle 六项抽取（自 settle/settle_extract.go 迁出）
//	├── match_symptom_zh.md           # 表象认同判别（自 guidance/guidance.go 迁出）
//	├── polish_zh.md                  # 历史案例润色（自 kbsearch/polish.go 迁出）
//	└── classify_zh.md                # confirm 应答三态分类（自 confirm/classify.go 迁出）
//
// 注：guidance 判别卡提示词（guidancePrompt/GenerateQuestions）为 31.4 旧形态，
// 31.5b 判定树落地后无生产消费方——31.6b 按规则 8 删除，未迁入本包。
//
// 对应 Python 代码：无（Go 侧 31.6b 新增域件；模板文本逐字管理——迁出原文
// 一字不改，identity 为用户逐字审定稿）。
package prompts
