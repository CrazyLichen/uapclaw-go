// Package prompts 诊断域提示词模板统一包：embed 内置兜底 + workspace 覆盖目录
// 外部替换（spec 31.6b §4.1）。覆盖文件放
// `~/.uapclaw/agent/workspace/prompts/diagnosis/<模板名>` 同名即可生效，
// 不存在/读失败静默回落 embed（覆盖是可选机制，不 fail）。
//
// 文件目录：
//
//	prompts/
//	├── doc.go                 # 包文档
//	├── embed.go               # embed.FS 模板嵌入
//	├── loader.go              # Load/MustLoad：workspace 覆盖优先 + embed 兜底
//	├── polish_zh.md                 # kbsearch 结论润色（排查建议默认；QA 验证版经覆盖目录替换，{question} 槽注入 query）
//	├── classify_zh.md               # confirm 应答三态分类
//	├── match_symptom_zh.md          # guidance 表象认同判别（{symptoms}/{response} 槽）
//	├── vision_extract_zh.md         # 截图现象抽取（intent）
//	├── settle_extract_zh.md         # settle 六项抽取
//	├── diagnosis_completion_zh.md   # QueryRewriter 诊断改写（装配注入）
//	└── diagnosis_identity_zh.md    # AgentNode 身份提示词（31.6b §4.2 定稿）
package prompts
