package attribution

import (
	"os"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/system_one"
)

// ──────────────────────────── 常量 ────────────────────────────

// SystemOnePath System One 线协议端点（jev.py:18）。
const SystemOnePath = "/v1/systemone"

// localKevPlaceholderKey 未配置 JEV_API_KEY 时本地 kev 部署接受的哨兵 key（jev.py:22）。
const localKevPlaceholderKey = "local-kev-placeholder"

// defaultJevSettings 仓内默认值（jev.py:15）。
var defaultJevSettings = map[string]string{
	"JEV_BASE_URL":  "http://localhost:8031",
	"JEV_MODEL":     "kev-latest",
	"JEV_API_KEY":   "",
	"JEV_THRESHOLD": "0.8",
}

// jevSettingKeys 设置键闭集（遍历顺序无关，仅用于环境变量收集）。
var jevSettingKeys = []string{"JEV_BASE_URL", "JEV_MODEL", "JEV_API_KEY", "JEV_THRESHOLD"}

// ──────────────────────────── 结构体 ────────────────────────────

// JevClient System One 决策模型客户端门面（jev.py:41）。
// 配置从 JEV_* 环境变量解析，缺省回落仓内默认值；核心客户端默认 api_base
// 指向 typesafe.ai，门面显式转发 JEV_BASE_URL。
type JevClient struct {
	// client 核心线协议客户端
	client *system_one.JevSystemOneClient
}

// ──────────────────────────── 导出函数 ────────────────────────────

// ResolveJevSettings 从环境变量解析 JEV_* 设置，缺省回落仓内默认值（jev.py:27）。
func ResolveJevSettings() map[string]string {
	settings := make(map[string]string, len(defaultJevSettings))
	for key, value := range defaultJevSettings {
		settings[key] = value
	}
	for _, key := range jevSettingKeys {
		if envValue := os.Getenv(key); envValue != "" {
			settings[key] = envValue
		}
	}
	return settings
}

// NewJevClient 构造门面：省略参数时按 JEV_* 环境变量与仓内默认解析（jev.py:50）。
// 空 api_key 以本地 kev 占位符补齐。
func NewJevClient(baseURL, model, apiKey string, timeout float64) *JevClient {
	settings := ResolveJevSettings()
	if baseURL == "" {
		baseURL = settings["JEV_BASE_URL"]
	}
	if model == "" {
		model = settings["JEV_MODEL"]
	}
	if apiKey == "" {
		apiKey = settings["JEV_API_KEY"]
	}
	if apiKey == "" {
		apiKey = localKevPlaceholderKey
	}
	if timeout == 0 {
		timeout = 30.0
	}
	client, _ := system_one.NewJevSystemOneClient(system_one.JevSystemOneClientConfig{
		APIKey:       apiKey,
		APIBase:      strings.TrimSuffix(baseURL, "/"),
		ModelName:    model,
		Timeout:      timeout,
		MaxRetries:   2,
		RetryBackoff: 0.5,
	})
	return &JevClient{client: client}
}

// SystemOne 发送一次决策请求并返回纯字典答案（jev.py:68）。
// 返回值按答案键展开为普通映射（Python model_dump 等价）。
func (c *JevClient) SystemOne(state any, questions map[string]any) (map[string]any, error) {
	response, err := c.client.SystemOne(state, questions, nil)
	if err != nil {
		return nil, err
	}
	answers := make(map[string]any, len(response.Answers))
	for key, answer := range response.Answers {
		answers[key] = answerToDict(answer)
	}
	return answers, nil
}

// Close 关闭底层 HTTP 客户端（jev.py:76）。
func (c *JevClient) Close() {
	c.client.Close()
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// answerToDict 把类型化答案展开为普通映射（model_dump 等价）。
func answerToDict(answer system_one.SystemOneAnswer) map[string]any {
	result := map[string]any{"type": answer.Type}
	switch answer.Type {
	case system_one.AnswerTypeNoul:
		if answer.Noul != nil {
			result["noul"] = *answer.Noul
		}
	case system_one.AnswerTypeChoice:
		if answer.Choice != nil {
			result["choice"] = *answer.Choice
		}
		if answer.Confidence != nil {
			result["confidence"] = *answer.Confidence
		}
		if answer.Probabilities != nil {
			result["probabilities"] = answer.Probabilities
		}
	case system_one.AnswerTypeScore:
		if answer.Score != nil {
			result["score"] = *answer.Score
		}
		if answer.Confidence != nil {
			result["confidence"] = *answer.Confidence
		}
		if answer.Legend != nil {
			result["legend"] = answer.Legend
		}
		if answer.Probabilities != nil {
			result["probabilities"] = answer.Probabilities
		}
	}
	return result
}
