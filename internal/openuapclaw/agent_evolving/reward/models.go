package reward

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"gopkg.in/yaml.v3"
)

// ──────────────────────────── 常量 ────────────────────────────

// VisionProbeVisionProbe 一张 32x32 红色方块（models.py:110-120 VISION_PROBE）。
const VisionProbe = "/9j/4AAQSkZJRgABAQAAAQABAAD/2wBDAAYEBQYFBAYGBQYHBwYIChAKCgkJChQODwwQFxQYGBcUFhYaHSUfGhsjHBYWICwgIyYn" +
	"KSopGR8tMC0oMCUoKSj/2wBDAQcHBwoIChMKChMoGhYaKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgo" +
	"KCgoKCgoKCj/wAARCAAgACADASIAAhEBAxEB/8QAHwAAAQUBAQEBAQEAAAAAAAAAAAECAwQFBgcICQoL/8QAtRAAAgEDAwIEAwUF" +
	"BAQAAAF9AQIDAAQRBRIhMUEGE1FhByJxFDKBkaEII0KxwRVS0fAkM2JyggkKFhcYGRolJicoKSo0NTY3ODk6Q0RFRkdISUpTVFVW" +
	"V1hZWmNkZWZnaGlqc3R1dnd4eXqDhIWGh4iJipKTlJWWl5iZmqKjpKWmp6ipqrKztLW2t7i5usLDxMXGx8jJytLT1NXW19jZ2uHi" +
	"4+Tl5ufo6erx8vP09fb3+Pn6/8QAHwEAAwEBAQEBAQEBAQAAAAAAAAECAwQFBgcICQoL/8QAtREAAgECBAQDBAcFBAQAAQJ3AAEC" +
	"AxEEBSExBhJBUQdhcRMiMoEIFEKRobHBCSMzUvAVYnLRChYkNOEl8RcYGRomJygpKjU2Nzg5OkNERUZHSElKU1RVVldYWVpjZGVm" +
	"Z2hpanN0dXZ3eHl6goOEhYaHiImKkpOUlZaXmJmaoqOkpaanqKmqsrO0tba3uLm6wsPExcbHyMnK0tPU1dbX2Nna4uPk5ebn6Onq" +
	"8vP09fb3+Pn6/9oADAMBAAIRAxEAPwDz+iiivmD9yCiiigAooooAKKKKAP/Z"

// SessionExtra 部分 provider 的请求额外体（models.py:14-15）。
var SessionExtra = map[string]map[string]any{
	"deepseek": {"thinking": map[string]any{"type": "enabled"}, "reasoning_effort": "low"},
	"qwen":     {"enable_thinking": false},
}

// PictureKinds 截图/交付图片的 base64 前缀 → MIME 类型（models.py:182）。
var PictureKinds = []struct {
	Prefix string
	MIME   string
}{
	{"iVBORw0KGgo", "image/png"},
	{"/9j/", "image/jpeg"},
	{"R0lGOD", "image/gif"},
	{"UklGR", "image/webp"},
}

// ──────────────────────────── 全局变量 ────────────────────────────

// fenceRe markdown 围栏剥离（models.py:326）。
var fenceRe = regexp.MustCompile("^```(?:json)?\\s*|\\s*```$")

// redRe 主色回答中的红色系词（models.py:123 RED）。
var redRe = regexp.MustCompile(`(?i)red|crimson|scarlet|红`)

// chineseRe 中文字符（models.py:205）。
var chineseRe = regexp.MustCompile(`[\x{4e00}-\x{9fff}]`)

// placeholderRe config.yaml 值里的 ${VAR} / ${VAR:-default}（models.py:78）。
var placeholderRe = regexp.MustCompile(`\$\{([^}]+)\}`)

// visionUnsupportedRe 探测报错中的不支持读图语义（models.py:154-156）。
var visionUnsupportedRe = regexp.MustCompile(`(?i)image|vision|multimodal`)
var visionNotSupportRe = regexp.MustCompile(`(?i)not support|unsupported`)

// ──────────────────────────── 结构体 ────────────────────────────

// ImagePart 一次 JSON 调用随带的图片（models.py:303 images 参数元组）。
type ImagePart struct {
	// Label 图片前的说明文本
	Label string
	// Data 图片 base64 数据
	Data string
}

// Model agent-core 模型客户端上的一个 JSON 应答模型（models.py:284-329）。
// 客户端与归因 agent 共用同一套：归一 OpenAI 兼容端点、按 provider 走、保持
// Reward 的无时间上限策略。一次失败调用（错误/断连/非 JSON 回复）再试一次。
type Model struct {
	// Name 模型名（models.py:297）
	Name string
	// BaseURL API 基址（models.py:298）
	BaseURL string
	// Extra 请求额外体（models.py:299）
	Extra map[string]any
	// Vision 显式读图声明（models.py:300；nil=未声明交给探测）
	Vision *bool
	// client 底层模型客户端（models.py:301 entry.to_team_model_config().build()）
	client model_clients.BaseModelClient
}

// ──────────────────────────── 导出函数 ────────────────────────────

// SessionsRoot JiuwenSwarm 会话目录（session.py:8-11）。
func SessionsRoot() string {
	home := os.Getenv("JIUWENSWARM_HOME")
	if home == "" {
		userHome, _ := os.UserHomeDir()
		home = filepath.Join(userHome, ".jiuwenswarm")
	}
	return filepath.Join(home, "agent", "sessions")
}

// LatestSessionHistory 最近写入的会话 history.jsonl：正在评估的那次会话
// （session.py:14-19）。
func LatestSessionHistory() (string, error) {
	root := SessionsRoot()
	matches, _ := filepath.Glob(filepath.Join(root, "*", "history.jsonl"))
	if len(matches) == 0 {
		return "", fmt.Errorf("no JiuwenSwarm session history under %s", root)
	}
	type entry struct {
		path  string
		mtime int64
	}
	entries := make([]entry, 0, len(matches))
	for _, path := range matches {
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		entries = append(entries, entry{path, info.ModTime().UnixNano()})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].mtime > entries[j].mtime })
	if len(entries) == 0 {
		return "", fmt.Errorf("no JiuwenSwarm session history under %s", root)
	}
	return entries[0].path, nil
}

// SessionModel 最近一次 JiuwenSwarm 会话用的模型名（最后一条 context.usage 记录）
// （models.py:18-27 session_model）。
func SessionModel() (string, error) {
	history, err := LatestSessionHistory()
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(history)
	if err != nil {
		return "", err
	}
	name := ""
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.Contains(line, `"context.usage"`) {
			continue
		}
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil {
			continue
		}
		if model, ok := record["model"].(string); ok && model != "" {
			name = model
		}
	}
	if name == "" {
		return "", fmt.Errorf("the latest JiuwenSwarm session has no model record yet")
	}
	return name, nil
}

// JiuwenswarmModels config.yaml 的 models.defaults 各条目的 model_client_config
// （models.py:30-47）。
func JiuwenswarmModels(text string) []map[string]any {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return plainScanModels(text)
	}
	models, _ := doc["models"].(map[string]any)
	defaults, _ := models["defaults"].([]any)
	clients := []map[string]any{}
	for _, item := range defaults {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if client, ok := m["model_client_config"].(map[string]any); ok {
			clients = append(clients, client)
		}
	}
	return clients
}

// EnvFileValues .env 文件的 KEY=VALUE 行（跳过注释与空行，去包裹引号）
// （models.py:50-59）。
func EnvFileValues(path string) map[string]string {
	values := map[string]string{}
	data, err := os.ReadFile(path)
	if err != nil {
		return values
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || !strings.Contains(line, "=") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		parts := strings.SplitN(line, "=", 2)
		key := strings.TrimSpace(parts[0])
		value := strings.Trim(strings.TrimSpace(parts[1]), `"'`)
		values[key] = value
	}
	return values
}

// Expand config.yaml 的 ${VAR} 值：进程环境优先，缺了从 JiuwenSwarm .env 补；
// 两边都没有就报错，占位符永远不会被当 key 发出去（models.py:62-78）。
func Expand(value, envFile string) (string, error) {
	if !strings.Contains(value, "${") {
		return value, nil
	}
	values := EnvFileValues(envFile)
	var missing error
	expanded := placeholderRe.ReplaceAllStringFunc(value, func(found string) string {
		inner := found[2 : len(found)-1]
		name := strings.Split(inner, ":-")[0]
		if v, ok := values[name]; ok && v != "" {
			return v
		}
		if v, ok := os.LookupEnv(name); ok && v != "" {
			return v
		}
		if idx := strings.Index(inner, ":-"); idx >= 0 {
			return inner[idx+2:]
		}
		missing = &expandError{name: name, envFile: envFile}
		return ""
	})
	if missing != nil {
		return "", missing
	}
	return expanded, nil
}

// ModelConfig 模型配置字典："session"（或 {"model": "session", ...覆盖项}）表示
// 用 JiuwenSwarm 会话正在跑的模型，地址与 key 来自 ~/.jiuwenswarm/config/config.yaml
// （其 supports_vision 变 "vision"，不再探测）（models.py:81-100）。
func ModelConfig(value any) (any, error) {
	overrides := map[string]any{}
	if m, ok := value.(map[string]any); ok {
		for k, v := range m {
			overrides[k] = v
		}
	}
	isSession := false
	if s, ok := value.(string); ok && s == "session" {
		isSession = true
	}
	if m, ok := overrides["model"].(string); ok && m == "session" {
		isSession = true
	}
	if !isSession {
		return value, nil
	}
	name, err := SessionModel()
	if err != nil {
		return nil, err
	}
	configFile := filepath.Join(filepath.Dir(filepath.Dir(SessionsRoot())), "config", "config.yaml")
	data, err := os.ReadFile(configFile)
	if err != nil {
		return nil, err
	}
	var client map[string]any
	for _, candidate := range JiuwenswarmModels(string(data)) {
		if candidate["model_name"] == name {
			client = candidate
			break
		}
	}
	if client == nil {
		return nil, fmt.Errorf("model %q of the session is not in %s", name, configFile)
	}
	var extra map[string]any
	for key, value := range SessionExtra {
		if strings.Contains(strings.ToLower(name), key) {
			extra = value
			break
		}
	}
	delete(overrides, "model")
	envFile := filepath.Join(filepath.Dir(configFile), ".env")
	var fillErr error
	route := map[string]any{
		"model":      name,
		"base_url":   expandOf(client, "api_base", envFile, &fillErr),
		"api_key":    expandOf(client, "api_key", envFile, &fillErr),
		"extra_body": extra,
	}
	if vision, ok := client["supports_vision"].(bool); ok {
		route["vision"] = vision
	}
	for k, v := range overrides {
		route[k] = v
	}
	if fillErr != nil {
		return nil, fillErr
	}
	return route, nil
}

// expandOf client 字段展开（ModelConfig 内 api_base/api_key 的 Expand 包装）。
func expandOf(client map[string]any, key, envFile string, errp *error) string {
	value, err := Expand(stringOf(client[key]), envFile)
	if err != nil && *errp == nil {
		*errp = err
	}
	return value
}

// VisionCachePath 探测结果缓存位置：$REWARD_HOME/vision.json（缺省
// ~/.reward/vision.json）（models.py:126-128）。
func VisionCachePath() string {
	return filepath.Join(rewardHome(), "vision.json")
}

// CanSee 模型能否读图：配置 vision 已声明则直接用，否则走缓存探测
// （让模型命名一张红色方块的颜色）。答案不明或调用失败再试一次；仍不明则本次
// 不发截图并告警（不缓存，下次再问）（models.py:131-175）。
func CanSee(ctx context.Context, model *Model, log func(string), notes *[]string) (bool, error) {
	if model.Vision != nil {
		return *model.Vision, nil
	}
	path := VisionCachePath()
	cache := map[string]bool{}
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &cache)
	}
	key := fmt.Sprintf("v3|%s|%s", model.BaseURL, model.Name) // v3: v2 把 "Red (#FF0000)" 当了错色
	if cached, ok := cache[key]; ok {
		return cached, nil
	}
	problem := "no color in the answer"
	for range 2 {
		answer, err := model.JSON(ctx, "You describe images.",
			`What is the main color of the image? Reply {"color": "..."}.`,
			[]ImagePart{{Label: "", Data: VisionProbe}})
		if err != nil {
			problem = err.Error()
			if visionUnsupportedRe.MatchString(problem) && visionNotSupportRe.MatchString(problem) {
				cache[key] = false // 拒图的 API 就是看不见（models.py:152-158）
				break
			}
			continue
		}
		color, _ := answer["color"].(string)
		if strings.TrimSpace(color) != "" {
			cache[key] = redRe.MatchString(color)
			break
		}
	}
	if _, ok := cache[key]; !ok {
		if log != nil {
			log(fmt.Sprintf("vision probe for %s unclear: %s", model.Name, Clip(problem, 200)))
		}
		if notes != nil {
			*notes = append(*notes, fmt.Sprintf("没能确认模型 %s 能否看图，本次没有发截图；在 Reward 配置里写 \"vision\": true，"+
				"或在模型配置里写 supports_vision: true，可跳过试探。", model.Name))
		}
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err == nil {
		if data, err := json.MarshalIndent(cache, "", "  "); err == nil {
			if err := os.WriteFile(path, data, 0o644); err != nil && log != nil {
				log(fmt.Sprintf("vision probe result not saved: %v", err)) // 本轮答案仍有效，只是下次再问（models.py:173-174）
			}
		}
	}
	return cache[key], nil
}

// DataURL base64 图片的 data URL，带真实类型（PNG 页面被当 image/jpeg 发会被
// 部分 API 拒收）（models.py:185-188）。
func DataURL(data string) string {
	kind := "image/jpeg"
	for _, item := range PictureKinds {
		if strings.HasPrefix(data, item.Prefix) {
			kind = item.MIME
			break
		}
	}
	return fmt.Sprintf("data:%s;base64,%s", kind, data)
}

// ItemsOf 模型回复在第一个命中的 key 下的列表；回复本身是列表（部分模型丢掉
// 包裹对象）时直接当列表（models.py:191-201）。
func ItemsOf(found any, keys ...string) []any {
	if list, ok := found.([]any); ok {
		return list
	}
	if m, ok := found.(map[string]any); ok {
		for _, key := range keys {
			if list, ok := m[key].([]any); ok {
				return list
			}
		}
	}
	return []any{}
}

// IsChinese 文本是否含中文字符（models.py:204-205）。
func IsChinese(text string) bool {
	return chineseRe.MatchString(text)
}

// RequestedLanguageOf 宿主显式输出语言（models.py:208-216 set_requested_language；
// Python contextvar → Go 显式值传递，偏差同 D-22.10a-3 语境）。
func RequestedLanguageOf(language string) string {
	lang := strings.ToLower(strings.TrimSpace(language))
	if lang == "zh" || lang == "cn" {
		return "Chinese (简体中文)"
	}
	return "English"
}

// IsChineseAnswer Reward 该不该用中文写答案：请求语言优先于任务语言探测
// （models.py:224-229）。
func IsChineseAnswer(task, requested string) bool {
	if requested != "" {
		return strings.HasPrefix(requested, "Chinese")
	}
	return IsChinese(task)
}

// AnswerLanguageOf 本轮应答语言（models.py:232-237 set_language）。
func AnswerLanguageOf(task, requested string) string {
	if requested != "" {
		return requested
	}
	if chineseRe.MatchString(task) {
		return "Chinese (简体中文)"
	}
	return "English"
}

// NewModel 从路由配置构造模型（models.py:293-301 __init__；pool_entry 装配 →
// CreateModelClient 等价）。config 为 route dict（model/base_url/api_key/
// provider/extra_body/vision）。
func NewModel(config map[string]any) (*Model, error) {
	name := stringOf(config["model"])
	baseURL := stringOf(config["base_url"])
	apiKey := stringOf(config["api_key"])
	provider := stringOf(config["provider"])
	if provider == "" {
		provider = "OpenAI"
	}
	extra, _ := config["extra_body"].(map[string]any)
	vision := boolPtrOf(config["vision"])
	client, err := model_clients.CreateModelClient(
		&llmschema.ModelClientConfig{
			ClientID:       "reward",
			ClientProvider: provider,
			APIKey:         apiKey,
			APIBase:        baseURL,
			Extensions:     &llmschema.LLMExtensionsConfig{RequestExtraBody: extra},
		},
		&llmschema.ModelRequestConfig{
			ModelName: name,
		},
	)
	if err != nil {
		return nil, err
	}
	return &Model{Name: name, BaseURL: baseURL, Extra: extra, Vision: vision, client: client}, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// JSON 一次 JSON 应答调用（models.py:303-329）：系统提示 + 语言指令 + 仅一个
// JSON 对象；一次失败再试一次；剥掉 markdown 围栏后解析。
func (m *Model) JSON(ctx context.Context, system, user string, images []ImagePart) (map[string]any, error) {
	content := []map[string]any{{"type": "text", "text": user}}
	for _, img := range images {
		content = append(content,
			map[string]any{"type": "text", "text": img.Label},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": DataURL(img.Data)}})
	}
	// models.py:308-314 语言指令由调用方（pipeline）按 AnswerLanguageOf 拼进 system
	fullSystem := system + "\nReply with one JSON object only."
	userContent := any(user)
	if len(images) > 0 {
		userContent = content
	}
	params := model_clients.NewDictsMessagesParam([]map[string]any{
		{"role": "system", "content": fullSystem},
		{"role": "user", "content": userContent},
	})
	options := []model_clients.InvokeOption{
		model_clients.WithResponseFormat(map[string]any{"type": "json_object"}),
	}
	var lastErr error
	for range 2 { // 一次重试（models.py:318）
		response, err := m.client.Invoke(ctx, params, options...)
		if err != nil {
			lastErr = err
			continue
		}
		text := answerText(response)
		stripped := fenceRe.ReplaceAllString(strings.TrimSpace(text), "")
		var answer map[string]any
		if json.Unmarshal([]byte(stripped), &answer) != nil {
			lastErr = fmt.Errorf("model reply is not JSON: %s", Clip(text, 200))
			continue
		}
		return answer, nil
	}
	return nil, lastErr
}

// ──────────────────────────── 辅助函数（本包内通用） ────────────────────────────

// expandError ${VAR} 未设置（models.py:76 的异常等价）。
type expandError struct {
	name    string
	envFile string
}

// Error 实现 error 接口。
func (e *expandError) Error() string {
	return fmt.Sprintf("${%s} in config.yaml is not set (environment or %s)", e.name, e.envFile)
}

// stringOf any → 非空字符串。
func stringOf(value any) string {
	s, _ := value.(string)
	return s
}

// boolPtrOf any → *bool（仅布尔值生效）。
func boolPtrOf(value any) *bool {
	if b, ok := value.(bool); ok {
		return &b
	}
	return nil
}

// plainScanModels 无 yaml 时的普通扫描（models.py:39-47 的 Go 等价分支；
// Go 侧 yaml 常在，此分支为解析失败兜底）。
func plainScanModels(text string) []map[string]any {
	clients := []map[string]any{}
	blocks := strings.Split(text, "model_client_config:")
	for _, block := range blocks[1:] {
		fields := map[string]any{}
		head := strings.Split(block, "model_config_obj:")[0]
		for _, key := range []string{"model_name", "api_base", "api_key"} {
			re := regexp.MustCompile(`(?m)^\s*` + key + `:\s*(.+?)\s*$`)
			if found := re.FindStringSubmatch(head); found != nil {
				fields[key] = strings.Trim(strings.TrimSpace(found[1]), `"'`)
			}
		}
		clients = append(clients, fields)
	}
	return clients
}

// answerText 核心模型响应的答案文本（models.py:263-270）。
func answerText(response *llmschema.AssistantMessage) string {
	if response == nil {
		return ""
	}
	return response.Content.Text()
}
