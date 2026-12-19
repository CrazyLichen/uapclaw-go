package modelcontext

// wkshim.go WK 外部类型最小 shim（依赖闭包盘点 2026-12-30：sources/
// model_output/leaks/registry 实际读取的字段全集；字段名与 WK types/chat
// 包逐一同名，移植代码零改动）。适配偏差 D-KB-T-7：resources/issues/mcp
// 相关类型不引入。

// SearchResult 检索命中（WK types.SearchResult 的注册面字段子集，
// sources.go RegisterSearchResults 读取集）
type SearchResult struct {
	// ID chunk 主键
	ID string
	// KnowledgeID 文档 ID
	KnowledgeID string
	// KnowledgeBaseID 知识库 ID
	KnowledgeBaseID string
	// KnowledgeTitle 文档标题
	KnowledgeTitle string
	// KnowledgeFilename 文档文件名
	KnowledgeFilename string
	// ChunkIndex 文档内序号
	ChunkIndex int
	// ChunkType 分块类型
	ChunkType string
}

// ToolResult 工具结果渲染输入（WK types.ToolResult 渲染面字段子集，
// model_output.go / registry.go 读取集）
type ToolResult struct {
	// Success 成功标记（失败走 failedToolModelText 分支）
	Success bool
	// Output 文本输出
	Output string
	// Error 失败文案
	Error string
	// OutputFiles 输出文件清单（WK types.ToolResult 同名；渲染尾部文件提示段）
	OutputFiles []string
	// Data 结构化数据（search_results 行）
	Data map[string]interface{}
}

// MessageContentPart 多模态内容段（WK chat.MessageContentPart 子集）
type MessageContentPart struct {
	// Type 段类型（text/image_url）
	Type string
	// Text 文本
	Text string
}

// ToolCall 工具调用（WK chat.ToolCall 子集；本包 DecodeToolCalls 链消费）
type ToolCall struct {
	// Function 函数调用体
	Function struct {
		// Name 函数名
		Name string
		// Arguments JSON 参数串
		Arguments string
	}
}

// Message 消息（WK chat.Message 子集，leaks.go/registry.go 读取集）
type Message struct {
	// Role 角色
	Role string
	// Name 消息名（leaks.go 泄漏定位字段）
	Name string
	// Content 文本内容
	Content string
	// ReasoningContent 思考内容
	ReasoningContent string
	// MultiContent 多模态内容
	MultiContent []MessageContentPart
	// ToolCalls 工具调用
	ToolCalls []ToolCall
}

// WikiSourceKnowledgeID wiki 来源知识 ID（WK types 同名类型别名；sources.go
// spaceDocumentRef 分支消费——stored refs "knowledgeID|title" 只取 ID 段）
type WikiSourceKnowledgeID = string
