package schema

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	coreschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// MemoryItem 记忆项通用接口，统一不同算法的检索结果类型。
// 各算法的 RetrievedMemory 类型实现此接口，使 Retrieve() 可统一处理。
type MemoryItem interface {
	// FormatMemoryString 将记忆格式化为可注入上下文的文本。
	FormatMemoryString() string
	// MemoryFields 返回统一字段视图（供 Team rail 等消费方读取）。
	MemoryFields() MemoryFields
}

// MemoryFields 不同算法 retrieved memory / memory entry 的统一字段视图。
// Go 接口无字段访问，扩展 MemoryItem 与 TeamContextEvolutionRail 消费口径。
type MemoryFields struct {
	// ID 记忆标识
	ID string
	// Content 记忆内容（Cognition 由 experience 拼接）
	Content string
	// Title 标题
	Title string
	// Section 分类
	Section string
	// WhenToUse 使用条件
	WhenToUse string
	// Query 查询
	Query string
	// Experience 经验列表
	Experience []string
}

// MemoryFieldsFromEntry 从 Summarize 返回的 memory 对象提取统一字段视图。
// Python: TeamContextEvolutionRail._write_personal_and_handoff / _to_merged_item
func MemoryFieldsFromEntry(entry MemoryInterface) MemoryFields {
	switch m := entry.(type) {
	case *ACEMemory:
		if m == nil {
			return MemoryFields{}
		}
		return MemoryFields{ID: m.ID, Content: m.Content, Section: m.Section}
	case ACEMemory:
		return MemoryFields{ID: m.ID, Content: m.Content, Section: m.Section}
	case *ReasoningBankMemory:
		if m == nil {
			return MemoryFields{}
		}
		parts := make([]string, 0, len(m.Memory))
		for _, item := range m.Memory {
			if strings.TrimSpace(item.Content) != "" {
				parts = append(parts, item.Content)
			}
		}
		title := ""
		if len(m.Memory) > 0 {
			title = m.Memory[0].Title
		}
		return MemoryFields{ID: m.Query, Content: strings.Join(parts, "\n"), Title: title, Query: m.Query}
	case ReasoningBankMemory:
		return MemoryFieldsFromEntry(&m)
	case *ReMeMemory:
		if m == nil {
			return MemoryFields{}
		}
		return MemoryFields{Content: m.Content, WhenToUse: m.WhenToUse, Title: m.WhenToUse}
	case ReMeMemory:
		return MemoryFields{Content: m.Content, WhenToUse: m.WhenToUse, Title: m.WhenToUse}
	case *CognitionMemory:
		if m == nil {
			return MemoryFields{}
		}
		return MemoryFields{
			ID: m.ID, Content: joinNonEmptyExperience(m.Experience), Title: m.Description,
			Query: m.Query, Experience: append([]string(nil), m.Experience...),
		}
	case CognitionMemory:
		return MemoryFields{
			ID: m.ID, Content: joinNonEmptyExperience(m.Experience), Title: m.Description,
			Query: m.Query, Experience: append([]string(nil), m.Experience...),
		}
	default:
		return MemoryFields{}
	}
}

// ──────────────── ACE 系列 ────────────────

// ACESummarizeRequest ACE 摘要请求。
// 对齐 Python ACESummarizeRequest(BaseModel)。
type ACESummarizeRequest struct {
	// Matts MaTTS 模式：none/parallel/sequential，默认 "none"
	Matts string `json:"matts"`
	// Query 摘要查询
	Query string `json:"query"`
	// Trajectories 轨迹字符串列表
	Trajectories []string `json:"trajectories"`
	// GroundTruth 可选的参考答案
	GroundTruth *string `json:"ground_truth,omitempty"`
	// Feedback 可选的轨迹环境反馈
	Feedback []string `json:"feedback"`
}

// ACESummarizeResponse ACE 摘要响应。
// 对齐 Python ACESummarizeResponse(BaseModel)。
type ACESummarizeResponse struct {
	// Status 操作状态
	Status string `json:"status"`
	// Memory 创建或更新的记忆列表
	Memory []ACEMemory `json:"memory"`
}

// ACERetrieveRequest ACE 检索请求。
// 对齐 Python ACERetrieveRequest(BaseModel)，检索所有记忆。
type ACERetrieveRequest struct {
	// UserID 可选的用户标识
	UserID *string `json:"user_id,omitempty"`
}

// ACERetrievedMemory ACE 检索到的记忆条目。
// 对齐 Python ACERetrievedMemory(BaseModel)。
type ACERetrievedMemory struct {
	// ID 记忆标识
	ID string `json:"id"`
	// Section 记忆分类
	Section string `json:"section"`
	// Content 记忆内容
	Content string `json:"content"`
	// Helpful 有帮助计数
	Helpful int `json:"helpful"`
	// Harmful 有害计数
	Harmful int `json:"harmful"`
	// Neutral 中性计数
	Neutral int `json:"neutral"`
}

// ACERetrieveResponse ACE 检索响应。
// 对齐 Python ACERetrieveResponse(BaseModel)。
type ACERetrieveResponse struct {
	// Status 操作状态
	Status string `json:"status"`
	// MemoryString 格式化的记忆字符串
	MemoryString string `json:"memory_string"`
	// RetrievedMemory 检索到的记忆列表
	RetrievedMemory []ACERetrievedMemory `json:"retrieved_memory"`
}

// ──────────────── ReasoningBank 系列 ────────────────

// ReasoningBankSummarizeRequest ReasoningBank 摘要请求。
// 对齐 Python ReasoningBankSummarizeRequest(BaseModel)。
type ReasoningBankSummarizeRequest struct {
	// Matts MaTTS 模式：none/parallel/sequential，默认 "none"
	Matts string `json:"matts"`
	// Query 摘要查询
	Query string `json:"query"`
	// Trajectories 轨迹字符串列表
	Trajectories []string `json:"trajectories"`
	// Label 可选的轨迹标签列表
	Label []*bool `json:"label,omitempty"`
}

// ReasoningBankSummarizeResponse ReasoningBank 摘要响应。
// 对齐 Python ReasoningBankSummarizeResponse(BaseModel)。
type ReasoningBankSummarizeResponse struct {
	// Status 操作状态
	Status string `json:"status"`
	// Memory 创建或更新的记忆列表
	Memory []ReasoningBankMemory `json:"memory"`
}

// ReasoningBankRetrieveRequest ReasoningBank 检索请求。
// 对齐 Python ReasoningBankRetrieveRequest(BaseModel)。
type ReasoningBankRetrieveRequest struct {
	// Query 检索查询
	Query string `json:"query"`
	// TopK 检索返回数量，默认 5
	TopK int `json:"topk"`
}

// ReasoningBankRetrievedMemory ReasoningBank 检索到的记忆条目。
// 对齐 Python ReasoningBankRetrievedMemory(BaseModel)。
type ReasoningBankRetrievedMemory struct {
	// Title 记忆标题
	Title string `json:"title"`
	// Description 记忆描述
	Description string `json:"description"`
	// Content 记忆内容
	Content string `json:"content"`
}

// ReasoningBankRetrieveResponse ReasoningBank 检索响应。
// 对齐 Python ReasoningBankRetrieveResponse(BaseModel)。
type ReasoningBankRetrieveResponse struct {
	// Status 操作状态
	Status string `json:"status"`
	// MemoryString 格式化的记忆字符串
	MemoryString string `json:"memory_string"`
	// RetrievedMemory 检索到的记忆列表
	RetrievedMemory []ReasoningBankRetrievedMemory `json:"retrieved_memory"`
}

// ──────────────── ReMe 系列 ────────────────

// ReMeSummarizeRequest ReMe 摘要请求。
// 对齐 Python ReMeSummarizeRequest(BaseModel)。
type ReMeSummarizeRequest struct {
	// Matts MaTTS 模式：none/parallel/sequential，默认 "none"
	Matts string `json:"matts"`
	// Trajectories 轨迹字符串列表
	Trajectories []string `json:"trajectories"`
	// Score 可选的轨迹分数列表 (0-1)
	Score []float64 `json:"score,omitempty"`
}

// ReMeSummarizeResponse ReMe 摘要响应。
// 对齐 Python ReMeSummarizeResponse(BaseModel)。
type ReMeSummarizeResponse struct {
	// Status 操作状态
	Status string `json:"status"`
	// Memory 创建或更新的记忆列表
	Memory []ReMeMemory `json:"memory"`
}

// ReMeRetrieveRequest ReMe 检索请求。
// 对齐 Python ReMeRetrieveRequest(BaseModel)。
type ReMeRetrieveRequest struct {
	// Query 检索查询
	Query string `json:"query"`
	// TopKRetrieval 初始检索数量，默认 10
	TopKRetrieval int `json:"topk_retrieval"`
	// TopKRerank 重排序后保留数量，默认 5
	TopKRerank int `json:"topk_rerank"`
}

// ReMeRetrievedMemory ReMe 检索到的记忆条目。
// 对齐 Python ReMeRetrievedMemory(BaseModel)。
type ReMeRetrievedMemory struct {
	// WhenToUse 使用条件
	WhenToUse string `json:"when_to_use"`
	// Content 记忆内容
	Content string `json:"content"`
}

// ReMeRetrieveResponse ReMe 检索响应。
// 对齐 Python ReMeRetrieveResponse(BaseModel)。
type ReMeRetrieveResponse struct {
	// Status 操作状态
	Status string `json:"status"`
	// MemoryString 格式化的记忆字符串
	MemoryString string `json:"memory_string"`
	// RetrievedMemory 检索到的记忆列表
	RetrievedMemory []ReMeRetrievedMemory `json:"retrieved_memory"`
}

// ──────────────── 泛型 Response ────────────────

// SummarizeResponse 通用摘要响应，支持任意算法的 Memory 类型。
// 对齐 Python SummarizeResponse(BaseModel) 的 Union 字段，Go 用泛型实现。
// 泛型约束 T MemoryInterface：摘要响应的 Memory 必须是可向量化的完整记忆类型
// （ACEMemory/ReasoningBankMemory/ReMeMemory），与 RetrieveResponse 中的
// RetrievedMemory 快照类型区分（后者不实现 MemoryInterface，不需要向量化）。
// 使用示例：
//
//	SummarizeResponse[ACEMemory]      // ACE 算法
//	SummarizeResponse[ReasoningBankMemory] // ReasoningBank 算法
//	SummarizeResponse[ReMeMemory]     // ReMe 算法
type SummarizeResponse[T MemoryInterface] struct {
	// Status 操作状态
	Status string `json:"status"`
	// Memory 创建或更新的记忆列表（算法特定类型）
	Memory []T `json:"memory"`
}

// RetrieveResponse 通用检索响应，支持任意算法的 RetrievedMemory 类型。
// 对齐 Python RetrieveResponse(BaseModel) 的 Union 字段，Go 用泛型实现。
// 使用示例：
//
//	RetrieveResponse[ACERetrievedMemory]           // ACE 算法
//	RetrieveResponse[ReasoningBankRetrievedMemory]  // ReasoningBank 算法
//	RetrieveResponse[ReMeRetrievedMemory]          // ReMe 算法
type RetrieveResponse[T any] struct {
	// Status 操作状态
	Status string `json:"status"`
	// MemoryString 格式化的记忆字符串
	MemoryString string `json:"memory_string"`
	// RetrievedMemory 检索到的记忆列表（算法特定类型）
	RetrievedMemory []T `json:"retrieved_memory"`
}

// UnmarshalJSON 实现 json.Unmarshaler 接口。
// 对齐 Python default="none"，JSON 缺少 matts 字段时使用 "none" 默认值。
func (r *ACESummarizeRequest) UnmarshalJSON(data []byte) error {
	type alias ACESummarizeRequest
	var a alias
	a.Matts = "none" // 对齐 Python default
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*r = ACESummarizeRequest(a)
	return nil
}

// UnmarshalJSON 实现 json.Unmarshaler 接口。
// 对齐 Python default="none"，JSON 缺少 matts 字段时使用 "none" 默认值。
func (r *ReasoningBankSummarizeRequest) UnmarshalJSON(data []byte) error {
	type alias ReasoningBankSummarizeRequest
	var a alias
	a.Matts = "none" // 对齐 Python default
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*r = ReasoningBankSummarizeRequest(a)
	return nil
}

// UnmarshalJSON 实现 json.Unmarshaler 接口。
// 对齐 Python default=5，JSON 缺少 topk 字段时使用 5 默认值。
func (r *ReasoningBankRetrieveRequest) UnmarshalJSON(data []byte) error {
	type alias ReasoningBankRetrieveRequest
	var a alias
	a.TopK = 5 // 对齐 Python default
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*r = ReasoningBankRetrieveRequest(a)
	return nil
}

// UnmarshalJSON 实现 json.Unmarshaler 接口。
// 对齐 Python default="none"，JSON 缺少 matts 字段时使用 "none" 默认值。
func (r *ReMeSummarizeRequest) UnmarshalJSON(data []byte) error {
	type alias ReMeSummarizeRequest
	var a alias
	a.Matts = "none" // 对齐 Python default
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*r = ReMeSummarizeRequest(a)
	return nil
}

// UnmarshalJSON 实现 json.Unmarshaler 接口。
// 对齐 Python default=topk_retrieval=10/topk_rerank=5，
// JSON 缺少字段时使用对应默认值。
func (r *ReMeRetrieveRequest) UnmarshalJSON(data []byte) error {
	type alias ReMeRetrieveRequest
	var a alias
	a.TopKRetrieval = 10 // 对齐 Python default
	a.TopKRerank = 5     // 对齐 Python default
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*r = ReMeRetrieveRequest(a)
	return nil
}

// ──────────────────────────── 枚举 ────────────────────────────
// Ours（对比实验命名）类型别名，空子类与 ReMe 完全等价。
// 对齐 Python: schema/io_schema.py:904-940 Ours (Custom) Schemas。
type (
	// OursMemory 作者方法对比实验记忆类型（ReMe 空子类别名）
	OursMemory = ReMeMemory
	// OursSummarizeRequest 作者方法摘要请求
	OursSummarizeRequest = ReMeSummarizeRequest
	// OursSummarizeResponse 作者方法摘要响应
	OursSummarizeResponse = ReMeSummarizeResponse
	// OursRetrieveRequest 作者方法检索请求
	OursRetrieveRequest = ReMeRetrieveRequest
	// OursRetrievedMemory 作者方法检索记忆条目
	OursRetrievedMemory = ReMeRetrievedMemory
	// OursRetrieveResponse 作者方法检索响应
	OursRetrieveResponse = ReMeRetrieveResponse
)

// ──────────────────────────── 非导出函数 ────────────────────────────

// MemoryFields 实现 MemoryItem 统一字段视图。
func (m ACERetrievedMemory) MemoryFields() MemoryFields {
	return MemoryFields{ID: m.ID, Content: m.Content, Section: m.Section}
}

// FormatMemoryString 对齐 Python ACE 的记忆格式化。
// 输出格式：[{id}] helpful={helpful} harmful={harmful} neutral={neutral}\nSection: {section}\nContent: {content}
func (m ACERetrievedMemory) FormatMemoryString() string {
	return fmt.Sprintf("[%s] helpful=%d harmful=%d neutral=%d\nSection: %s\nContent: %s",
		m.ID, m.Helpful, m.Harmful, m.Neutral, m.Section, m.Content)
}

// MemoryFields 实现 MemoryItem 统一字段视图。
func (m ReasoningBankRetrievedMemory) MemoryFields() MemoryFields {
	return MemoryFields{Title: m.Title, Content: m.Content}
}

// FormatMemoryString 对齐 Python ReasoningBank 的记忆格式化。
// 输出格式：Title: {title}\nDescription: {desc}\nContent: {content}
func (m ReasoningBankRetrievedMemory) FormatMemoryString() string {
	return fmt.Sprintf("Title: %s\nDescription: %s\nContent: %s", m.Title, m.Description, m.Content)
}

// MemoryFields 实现 MemoryItem 统一字段视图。
func (m ReMeRetrievedMemory) MemoryFields() MemoryFields {
	return MemoryFields{WhenToUse: m.WhenToUse, Content: m.Content}
}

// FormatMemoryString 对齐 Python ReMe 的记忆格式化。
// 输出格式：When to use: {when_to_use}\nContent: {content}
func (m ReMeRetrievedMemory) FormatMemoryString() string {
	return fmt.Sprintf("When to use: %s\nContent: %s", m.WhenToUse, m.Content)
}

// ============================================================================
// Cognition Schemas
// ============================================================================

// CognitionMemory Cognition 算法记忆类型。
// Python: io_schema.py:771 CognitionMemory(BaseMemory)
type CognitionMemory struct {
	BaseMemory
	// ID 记忆标识
	ID string `json:"id"`
	// Query 原始用户查询
	Query string `json:"query"`
	// Description 记忆摘要
	Description string `json:"description"`
	// Experience 可执行经验列表
	Experience []string `json:"experience"`
	// IsCorrect 轨迹是否成功（nil 表示未知）
	IsCorrect *bool `json:"is_correct,omitempty"`
	// Attributes 动态 schema 分类标签
	Attributes map[string]any `json:"attributes"`
	// CreatedAt 创建时间
	CreatedAt time.Time `json:"created_at"`
}

// CognitionSummarizeRequest Cognition 摘要请求。
// Python: io_schema.py:873 CognitionSummarizeRequest
type CognitionSummarizeRequest struct {
	// Matts MaTTS 模式
	Matts string `json:"matts"`
	// Query 摘要查询
	Query string `json:"query"`
	// Trajectories 轨迹字符串列表
	Trajectories []string `json:"trajectories"`
	// IsCorrect 是否正确
	IsCorrect *bool `json:"is_correct,omitempty"`
}

// CognitionSummarizeResponse Cognition 摘要响应。
// Python: io_schema.py:880 CognitionSummarizeResponse
type CognitionSummarizeResponse struct {
	// Status 操作状态
	Status string `json:"status"`
	// Memory 创建的记忆列表
	Memory []CognitionMemory `json:"memory"`
}

// CognitionRetrieveRequest Cognition 检索请求。
// Python: io_schema.py:885 CognitionRetrieveRequest
type CognitionRetrieveRequest struct {
	// Query 查询
	Query string `json:"query"`
	// TopK 返回数量，默认 5
	TopK int `json:"topk"`
}

// CognitionRetrievedMemory Cognition 检索到的记忆条目。
// Python: io_schema.py:890 CognitionRetrievedMemory
type CognitionRetrievedMemory struct {
	// ID 记忆标识
	ID string `json:"id"`
	// Query 原始用户查询
	Query string `json:"query"`
	// Description 记忆摘要
	Description string `json:"description"`
	// Experience 可执行经验列表
	Experience []string `json:"experience"`
}

// CognitionRetrieveResponse Cognition 检索响应。
// Python: io_schema.py:897 CognitionRetrieveResponse
type CognitionRetrieveResponse struct {
	// Status 操作状态
	Status string `json:"status"`
	// MemoryString 格式化记忆文本
	MemoryString string `json:"memory_string"`
	// RetrievedMemory 检索到的记忆列表
	RetrievedMemory []CognitionRetrievedMemory `json:"retrieved_memory"`
}

// UnmarshalJSON 实现 JSON 默认值（matts="none"）。
func (r *CognitionSummarizeRequest) UnmarshalJSON(data []byte) error {
	type alias CognitionSummarizeRequest
	var a alias
	a.Matts = "none"
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*r = CognitionSummarizeRequest(a)
	return nil
}

// UnmarshalJSON 实现 JSON 默认值（topk=5）。
func (r *CognitionRetrieveRequest) UnmarshalJSON(data []byte) error {
	type alias CognitionRetrieveRequest
	var a alias
	a.TopK = 5
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*r = CognitionRetrieveRequest(a)
	return nil
}

// MemoryFields 实现 MemoryItem 统一字段视图。
func (m CognitionRetrievedMemory) MemoryFields() MemoryFields {
	return MemoryFields{
		ID: m.ID, Title: m.Description, Query: m.Query,
		Content: joinNonEmptyExperience(m.Experience), Experience: append([]string(nil), m.Experience...),
	}
}

// FormatMemoryString 格式化 Cognition 检索条目。
// Python: RetrieveResponse memory_string 构建口径
func (m CognitionRetrievedMemory) FormatMemoryString() string {
	return fmt.Sprintf("Query: %s\nDescription: %s\nExperience: %s",
		m.Query, m.Description, joinNonEmptyExperience(m.Experience))
}

// joinNonEmptyExperience 拼接非空 experience 条目（对齐 Python "; ".join(e for e in experience if e)）。
func joinNonEmptyExperience(experience []string) string {
	parts := make([]string, 0, len(experience))
	for _, item := range experience {
		if item != "" {
			parts = append(parts, item)
		}
	}
	return strings.Join(parts, "; ")
}

// ToVectorNode 将 CognitionMemory 转为 VectorNode。
// Python: io_schema.py:796 CognitionMemory.to_vector_node
func (m CognitionMemory) ToVectorNode() *coreschema.VectorNode {
	nodeID := fmt.Sprintf("cognition_%s_%s", m.WorkspaceID, m.ID)
	embeddingContent := fmt.Sprintf("Query: %s\nDescription: %s", m.Query, m.Description)
	memoryText := m.Description
	if len(m.Experience) > 0 {
		memoryText = strings.Join(m.Experience, "\n")
	}
	expRaw, _ := json.Marshal(m.Experience)
	attrRaw, _ := json.Marshal(m.Attributes)
	isCorrect := "none"
	if m.IsCorrect != nil {
		if *m.IsCorrect {
			isCorrect = "true"
		} else {
			isCorrect = "false"
		}
	}
	createdAt := m.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	return coreschema.NewVectorNode(nodeID, embeddingContent, nil, map[string]any{
		"type":            "exp_memory",
		"id":              m.ID,
		"workspace_id":    m.WorkspaceID,
		"query":           m.Query,
		"description":     m.Description,
		"is_correct":      isCorrect,
		"experience_json": string(expRaw),
		"attributes_json": string(attrRaw),
		"memory_text":     memoryText,
		"created_at":      createdAt.UTC().Format(time.RFC3339Nano),
	})
}

// NewCognitionMemoryFromVectorNode 从 VectorNode 反序列化 CognitionMemory。
// Python: io_schema.py:824 CognitionMemory.from_vector_node
func NewCognitionMemoryFromVectorNode(node *coreschema.VectorNode) *CognitionMemory {
	if node == nil {
		return nil
	}
	metadata := node.Metadata
	var query, description string
	var experience []string
	attributes := map[string]any{}
	if asString(metadata["type"]) != "exp_memory" && UseCrossAlgorithmFallback(node, "Cognition") {
		query, description, experience, attributes = CognitionFieldsFromMetadata(metadata, node)
	} else {
		expJSON := asString(metadata["experience_json"])
		if expJSON == "" {
			expJSON = "[]"
		}
		if parsed, ok := parseJSONObjectOrValue(expJSON); ok {
			if arr, ok := parsed.([]any); ok {
				for _, item := range arr {
					if item != nil && strings.TrimSpace(asString(item)) != "" {
						experience = append(experience, asString(item))
					}
				}
			}
		}
		attrJSON := asString(metadata["attributes_json"])
		if attrJSON == "" {
			attrJSON = "{}"
		}
		if parsed, ok := parseJSONObjectOrValue(attrJSON); ok {
			if m, ok := parsed.(map[string]any); ok {
				attributes = m
			}
		}
		query = strings.TrimSpace(asString(metadata["query"]))
		description = strings.TrimSpace(asString(metadata["description"]))
		if len(experience) == 0 {
			if fallback := asString(metadata["memory_text"]); fallback != "" {
				experience = []string{fallback}
			}
		}
		if description == "" {
			description = query
		}
		if query == "" {
			query = description
		}
	}
	var isCorrect *bool
	if raw, ok := metadata["is_correct"].(string); ok && raw != "none" && raw != "" {
		v := strings.EqualFold(raw, "true")
		isCorrect = &v
	} else if raw, ok := metadata["is_correct"].(bool); ok {
		v := raw
		isCorrect = &v
	}
	workspace := asString(metadata["workspace_id"])
	if workspace == "" {
		workspace = "default"
	}
	createdAt := parseTimeField(metadata, "created_at")
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	return &CognitionMemory{
		BaseMemory:  BaseMemory{WorkspaceID: workspace},
		ID:          asString(metadata["id"]),
		Query:       query,
		Description: description,
		Experience:  experience,
		IsCorrect:   isCorrect,
		Attributes:  attributes,
		CreatedAt:   createdAt,
	}
}
