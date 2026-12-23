package system_one

// SystemOneEndpoint System One 线协议端点（client.py:29）。
const SystemOneEndpoint = "/v1/systemone"

// 答案类型判别值（schema.py:58-90）。
const (
	// AnswerTypeNoul 是/否概率答案
	AnswerTypeNoul = "noul"
	// AnswerTypeChoice 选项答案
	AnswerTypeChoice = "choice"
	// AnswerTypeScore 评分答案
	AnswerTypeScore = "score"
)

// SystemOneUsage 一次 System One 评估的 token 用量（schema.py:90）。
type SystemOneUsage struct {
	// InputTokens 输入 token 数
	InputTokens int `json:"input_tokens"`
	// OutputTokens 输出 token 数
	OutputTokens int `json:"output_tokens"`
	// Cost 网关提供的请求成本（可空）
	Cost *float64 `json:"cost,omitempty"`
}

// SystemOneResponse 线协议响应（schema.py:110）。
type SystemOneResponse struct {
	// ID 网关请求 id（可空）
	ID *string `json:"id"`
	// Provider 服务提供方（可空）
	Provider *string `json:"provider"`
	// Model 模型名
	Model string `json:"model"`
	// Answers 按问题键的类型化答案
	Answers map[string]SystemOneAnswer `json:"answers"`
	// Usage token 用量
	Usage SystemOneUsage `json:"usage"`
}

// SystemOneAnswer 判别联合答案：noul/choice/score 三态。
type SystemOneAnswer struct {
	// Type 答案类型判别值
	Type string `json:"type"`
	// Noul 是的概率（noul 答案）
	Noul *float64 `json:"noul,omitempty"`
	// Choice 最高概率选项（choice 答案）
	Choice *string `json:"choice,omitempty"`
	// Score 概率加权分（score 答案）
	Score *float64 `json:"score,omitempty"`
	// Confidence 分布导出的置信度（choice/score 答案）
	Confidence *float64 `json:"confidence,omitempty"`
	// Probabilities 每选项/等级的概率分布（choice/score 答案）
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
	// Legend 等级到判据的映射（score 答案）
	Legend map[string]string `json:"legend,omitempty"`
}
