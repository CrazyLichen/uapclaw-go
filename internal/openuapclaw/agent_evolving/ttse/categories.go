package ttse

import "strings"

// ──────────────────────────── 结构体 ────────────────────────────

// Category 闭集业务类目定义。
// Python: categories.py DEFAULT_CATEGORIES 元素（id/name/description/select_when/dont_select_when）
type Category struct {
	// ID 类目唯一标识
	ID string
	// Name 展示名称
	Name string
	// Description 描述
	Description string
	// SelectWhen 路由到此类的条件
	SelectWhen string
	// DontSelectWhen 不应路由到此类的条件
	DontSelectWhen string
}

// ──────────────────────────── 常量 ────────────────────────────

// OtherCategory 兜底类目 id。
// Python: categories.py OTHER_CATEGORY
const OtherCategory = "other"

// ──────────────────────────── 全局变量 ────────────────────────────

// DefaultCategories 闭集业务类目（与 taxonomy_config.tree_root_categories 字节一致）。
// Python: categories.py DEFAULT_CATEGORIES（10 业务类目 + other）
var DefaultCategories = []Category{
	{
		ID:          "external-service-automation",
		Name:        "External service automation and integrations",
		Description: "Operate a named remote app, SaaS product, API, connector, account or cloud service.",
		SelectWhen: "Route here only when the primary action is to read or change state " +
			"in an external service or connected account.",
		DontSelectWhen: "Do not route local files, source code, datasets, media, science models, " +
			"security investigations or simulated environments here.",
	},
	{
		ID:          "documents-office-and-records",
		Name:        "Documents, office files and records",
		Description: "Create, read, convert, extract from or edit local document and office-file artifacts.",
		SelectWhen: "Route here when the primary object is a PDF, Word, PPT, spreadsheet, " +
			"CSV, form, contract, report or record file.",
		DontSelectWhen: "Do not route remote service operations, source-code work, raw media tasks, " +
			"dataset analytics or scientific modeling here.",
	},
	{
		ID:          "data-analytics-and-visualization",
		Name:        "Data analytics, BI and visualization",
		Description: "Analyze structured data to compute metrics, patterns, features, models, charts or business conclusions.",
		SelectWhen: "Route here when the primary object is a dataset or table and the goal is " +
			"analysis, cleaning, modeling or visualization.",
		DontSelectWhen: "Do not route office-file formatting, remote service operation, source-code " +
			"implementation, security forensics or physical-science modeling here.",
	},
	{
		ID:          "software-engineering-devops",
		Name:        "Software engineering and DevOps",
		Description: "Modify, test, build, migrate, review or operate software projects and developer infrastructure.",
		SelectWhen: "Route here when the primary object is source code, a repository, build " +
			"system, runtime environment, CI job or developer workflow.",
		DontSelectWhen: "Do not route remote business app operations, document processing, media " +
			"tasks, scientific domain work or security investigations here unless " +
			"code work is primary.",
	},
	{
		ID:          "security-privacy-and-risk",
		Name:        "Security, privacy and risk analysis",
		Description: "Investigate or reduce security, privacy, vulnerability, network, identity or operational risk.",
		SelectWhen: "Route here when the primary goal is security assessment, threat detection, " +
			"vulnerability handling, forensics, hardening or risk reporting.",
		DontSelectWhen: "Do not route ordinary software testing, generic API automation, normal " +
			"document redaction, business analytics or scientific signal analysis here.",
	},
	{
		ID:          "media-multimodal-and-creative",
		Name:        "Media, multimodal and creative processing",
		Description: "Transform or understand audio, video, images, graphics, 3D assets or multimodal creative content.",
		SelectWhen: "Route here when the primary object is media content rather than a document " +
			"file, dataset, remote service or codebase.",
		DontSelectWhen: "Do not route office-document OCR, structured data analysis, source-code " +
			"work, remote SaaS operation or scientific modeling here.",
	},
	{
		ID:          "science-engineering-modeling",
		Name:        "Science, engineering and mathematical modeling",
		Description: "Solve domain equations, simulations or analyses in science, engineering, math or physical systems.",
		SelectWhen: "Route here when scientific or engineering domain semantics are primary, " +
			"even if code or data processing is involved.",
		DontSelectWhen: "Do not route generic software work, business analytics, remote API " +
			"operations, document processing, media editing or security forensics here.",
	},
	{
		ID:          "search-research-and-knowledge",
		Name:        "Search, research and knowledge work",
		Description: "Find, retrieve, verify, cite or organize information from sources or reference datasets.",
		SelectWhen: "Route here when the primary goal is evidence gathering, lookup, literature " +
			"work, knowledge retrieval or information organization.",
		DontSelectWhen: "Do not route execution in a remote account, local file editing, source-code " +
			"work, media processing, data modeling or security investigation here.",
	},
	{
		ID:          "embodied-simulation-and-interactive-tasks",
		Name:        "Embodied, simulated and interactive tasks",
		Description: "Act inside simulated, embodied, game-like or interactive environments with state and actions.",
		SelectWhen: "Route here when the primary task is navigation, object manipulation, " +
			"environment state change, game-state reasoning or action execution.",
		DontSelectWhen: "Do not route real SaaS APIs, local files, source-code work, media " +
			"processing, data analysis or physical-system modeling here.",
	},
	{
		ID:          "skill-agent-meta-workflows",
		Name:        "Agent, skill and workflow meta tasks",
		Description: "Work on skills, agents, prompts, memory, retrieval, benchmarks, plans or orchestration itself.",
		SelectWhen: "Route here only when the task is about building, testing, evaluating or " +
			"coordinating the agent/skill system.",
		DontSelectWhen: "Do not route normal domain tasks here just because they may use a skill or agent internally.",
	},
	{
		ID:             OtherCategory,
		Name:           "Other",
		Description:    "Rules that do not fit any of the listed business scenarios.",
		SelectWhen:     "Route here when no other category is a clear primary fit.",
		DontSelectWhen: "Do not use this when a listed scenario clearly applies.",
	},
}

// ──────────────────────────── 导出函数 ────────────────────────────

// CategoryIDs 返回闭集类目 id，other 恒排最后。
// Python: categories.py:173-186 category_ids
func CategoryIDs(categories []Category) []string {
	rows := categories
	if rows == nil {
		rows = DefaultCategories
	}
	ids := make([]string, 0, len(rows))
	seen := map[string]bool{}
	for _, row := range rows {
		cid := strings.TrimSpace(row.ID)
		if cid == "" || seen[cid] {
			continue
		}
		seen[cid] = true
		if cid != OtherCategory {
			ids = append(ids, cid)
		}
	}
	ids = append(ids, OtherCategory)
	return ids
}

// CategoryByID 返回 id → 类目的映射（缺 other 自动补）。
// Python: categories.py:189-211 category_by_id
func CategoryByID(categories []Category) map[string]Category {
	rows := categories
	if rows == nil {
		rows = DefaultCategories
	}
	out := make(map[string]Category, len(rows)+1)
	for _, row := range rows {
		cid := strings.TrimSpace(row.ID)
		if cid == "" {
			continue
		}
		name := row.Name
		if name == "" {
			name = cid
		}
		out[cid] = Category{
			ID:             cid,
			Name:           name,
			Description:    row.Description,
			SelectWhen:     row.SelectWhen,
			DontSelectWhen: row.DontSelectWhen,
		}
	}
	if _, ok := out[OtherCategory]; !ok {
		out[OtherCategory] = Category{
			ID:             OtherCategory,
			Name:           "Other",
			Description:    "Rules that do not fit any of the listed business scenarios.",
			SelectWhen:     "Route here when no other category is a clear primary fit.",
			DontSelectWhen: "Do not use this when a listed scenario clearly applies.",
		}
	}
	return out
}

// NormalizeCategory 把任意值映射到闭集类目；未知值归 other。
// Python: categories.py:214-221 normalize_category
func NormalizeCategory(value any, valid ...string) string {
	allowed := map[string]bool{}
	if len(valid) > 0 && valid[0] != "" {
		// 兼容调用方传单个逗号? Python valid 是 Iterable[str]；Go 侧约定 valid 为复
		// 数可变参数列表，任一项非空即作为白名单集合。
		for _, item := range valid {
			if item != "" {
				allowed[item] = true
			}
		}
	} else {
		for _, cid := range CategoryIDs(nil) {
			allowed[cid] = true
		}
	}
	allowed[OtherCategory] = true
	cid := strings.TrimSpace(anyToString(value))
	if allowed[cid] {
		return cid
	}
	return OtherCategory
}

// FormatCategoriesForPrompt 渲染闭集类目供分类 LLM 使用。
// Python: categories.py:224-240 format_categories_for_prompt
func FormatCategoriesForPrompt(categories []Category) string {
	byID := CategoryByID(categories)
	ids := CategoryIDs(categories)
	var lines []string
	for _, cid := range ids {
		payload, ok := byID[cid]
		if !ok {
			payload = Category{ID: cid, Name: cid}
		}
		lines = append(lines, "- "+cid+": "+payload.Name)
		if desc := strings.TrimSpace(payload.Description); desc != "" {
			lines = append(lines, "  Description: "+desc)
		}
		if selectWhen := strings.TrimSpace(payload.SelectWhen); selectWhen != "" {
			lines = append(lines, "  Select when: "+selectWhen)
		}
		if dont := strings.TrimSpace(payload.DontSelectWhen); dont != "" {
			lines = append(lines, "  Don't select when: "+dont)
		}
	}
	return strings.Join(lines, "\n")
}
