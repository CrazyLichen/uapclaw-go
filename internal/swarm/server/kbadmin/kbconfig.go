package kbadmin

import (
	"encoding/json"
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
)

// ──────────────────────────── 常量 ────────────────────────────

// KBConfig kb_info.config_json 的解析结果（kbadmin 编排消费面）。
// 31.5m 反馈⑥曾将检索参数与 AI 增强从库配置摘除（检索走「请求级 → 代码
// 默认」resolvedRetrievalDefaults）；2026-12-10 用户拍板恢复库级 AI 增强
// （问题生成）解析——两级合并语义：文档级覆盖存在时整体覆盖库级，否则
// 回落库级，都未配置 = 关闭。检索参数保持摘除态不恢复；旧 config_json 中
// 残留 retrieval 键由 struct unmarshal 容错忽略。
type KBConfig struct {
	// MaxFileMB 单文件上限（MB），D-30-5-1 回填消费点
	MaxFileMB int `json:"max_file_mb"`
	// Chunker 切分配置（含父子分块 enable_parent_child——库级既有能力）
	Chunker ChunkerConfig `json:"chunker"`
	// Embedding 向量化配置，D-30-1-4 回填消费点
	Embedding EmbeddingEndpointConfig `json:"embedding"`
	// Store 向量存储 provider 配置（spec §9 分派；缺省 chroma）
	Store StoreConfig `json:"store"`
	// Rerank 重排序 per-KB 配置（31.5a 拍板 8：per-KB 显式 > 全局默认 > 未配置不启用）
	Rerank RerankConfig `json:"rerank"`
	// Enhance AI 增强（问题生成）库级配置（2026-12-10 恢复；文档级
	// DocParseOverride.Enhance 整体覆盖；都不存在 = 关闭）
	Enhance EnhanceConfig `json:"enhance"`
	// ImageCaption 图像描述库级覆盖（2026-12-29 用户拍板：解析默认显式关闭——
	// 段缺失/未配时回落 {enabled:false}，不再走 nil=自动；库级显式配置
	// {"enabled":true} 才启用；文档级 DocParseOverride.ImageCaption 仍优先于库级）
	ImageCaption *DocImageCaptionOverride `json:"image_caption,omitempty"`
	// GraphStrategy 图扩展策略（graph 类型库检索段 graph_strategy 键：
	// "beam"=默认 / "one_hop"=LightRAG 复刻；2026-12-11 spec §三。
	// 31.5m 摘除检索配置段后此处是唯一的库级图检索配置入口）
	GraphStrategy string `json:"graph_strategy"`
	// GraphKeywordExtraction OneHop 关键词抽取 LLM 开关（2026-12-12 拍板：
	// 默认 false=嵌入直查；config_json graph_keyword_extraction 键）
	GraphKeywordExtraction bool `json:"graph_keyword_extraction"`
	// GraphRelatedHops OneHop 关系扩展跳数（2026-12-13 增强项：1=默认一跳 /
	// 2=对端实体再扩一阶；config_json graph_related_hops 键，0 视为 1）
	GraphRelatedHops int `json:"graph_related_hops"`
}

// RerankConfig per-KB rerank 配置（与 EmbeddingEndpointConfig 同构；空段回落全局默认）
type RerankConfig struct {
	// APIKey API 密钥
	APIKey string `json:"api_key"`
	// BaseURL 服务端点地址
	BaseURL string `json:"base_url"`
	// Model 模型名称
	Model string `json:"model"`
}

// parseOptions ParseKBConfig 内部选项
type parseOptions struct {
	globalEmbed  config.GlobalEndpoint
	globalRerank config.GlobalEndpoint
	globalSet    bool
}

// RetrievalRuntime 检索生效参数（31.5m：KB 级检索配置摘除后的代码默认，
// 非持久化；请求级 SearchTestRequest 字段临时覆盖）
type RetrievalRuntime struct {
	// TopK 检索默认条数（对齐 WeKnora embedding_top_k）
	TopK int
	// VectorThreshold 向量腿融合前余弦阈值（WeKnora vector_threshold 对齐，
	// 2026-12-18 用户拍板默认 0.15；请求级 ScoreThreshold 显式覆盖）
	VectorThreshold float64
	// KeywordThreshold 关键词腿阈值（-bm25 归一分，WeKnora 对齐）
	KeywordThreshold float64
	// RerankThreshold rerank 精排阈值（rerank 启用时生效）
	RerankThreshold float64
	// IndexType 检索模式：vector / bm25 / hybrid
	IndexType string
	// UseGeneratedQuestions 生成问题召回开关
	UseGeneratedQuestions bool
	// EnableQueryExpansion 查询扩展兜底开关（31.5z 对齐 WeKnora
	// enable_query_expansion 默认 true——低召回时本地变体仅关键词路兜底）
	// RerankTopK rerank 后返回条数（31.5w 对齐 WeKnora rerank_top_k；
	// D-31.5w-1：代码默认 10）
	RerankTopK           int
	EnableQueryExpansion bool
}

// EnhanceConfig AI 增强（extracting 后处理）运行时配置（30.4）。
// 2026-12-10 恢复库级解析（KBConfig.Enhance）——文档级 DocParseOverride.Enhance
// 整体覆盖库级，都未配置默认关闭；Model 留空回落 is_default 条目。
// 库级不支持 CustomInstructions（用户拍板：doc 级保留）。
type EnhanceConfig struct {
	// Model enhance 用模型（config.yaml models.defaults 条目的 alias 或 model_name；
	// 留空/未命中回落 is_default 条目——spec §5 三级匹配）
	Model string `json:"model"`
	// QuestionCount 每 chunk 生成问题数（默认 3，上限 10，0=关闭——WK QuestionGenerationConfig 对齐）
	QuestionCount int `json:"question_count"`
	// Enabled 生成问题开关（默认 false——显式开启才生成）
	Enabled bool `json:"enabled"`
	// SummaryEnabled 摘要+标签子项开关（31.5m-ui：WeKnora 文档摘要区对齐；
	// nil = 开启默认）
	SummaryEnabled *bool `json:"summary_enabled,omitempty"`
}

// DocParseOverride 文档级解析覆盖（31.5m 反馈①：随 kb.file.upload_complete
// 下发，落 doc.MetaJSON；nil 段 = 跟随库配置/默认。对齐 WeKnora
// KnowledgeProcessOverrides：切分/增强/图像描述均为 per-doc，检索不入此结构）。
type DocParseOverride struct {
	// Chunker 切分器覆盖（31.5b 反馈②既有语义）
	Chunker *ChunkerConfig `json:"chunker,omitempty"`
	// Enhance AI 增强覆盖（30.4 下沉文档级）
	Enhance *DocEnhanceOverride `json:"enhance,omitempty"`
	// ImageCaption 图像描述覆盖（31.5m 新增；nil = 自动：有可用视觉模型即启用）
	ImageCaption *DocImageCaptionOverride `json:"image_caption,omitempty"`
}

// DocEnhanceOverride 文档级 AI 增强覆盖（对齐 WeKnora question_generation_config
// + enhance 模型位；Enabled=false 时问题生成跳过）。
type DocEnhanceOverride struct {
	// Enabled 问题生成开关（文档级显式开关；默认关闭——显式开启才生成）
	Enabled bool `json:"enabled"`
	// Model enhance 用模型（alias 或 model_name；空 = 回落 is_default 条目）
	Model string `json:"model,omitempty"`
	// QuestionCount 每 chunk 生成问题数（1-10，0 = 默认 3）
	QuestionCount int `json:"question_count,omitempty"`
	// CustomInstructions 问题生成自定义指令（追加进 prompt；对齐 WeKnora
	// question_generation_config.custom_instructions，上限 4000 字符）
	CustomInstructions string `json:"custom_instructions,omitempty"`
	// SummaryEnabled 摘要+标签子项开关（WeKnora uploadConfirm 文档摘要区对齐；
	// nil = 开启默认，false = 跳过摘要/标签仅做问题生成）
	SummaryEnabled *bool `json:"summary_enabled,omitempty"`
}

// DocImageCaptionOverride 文档级图像描述覆盖（对齐 WeKnora vlm_config 子集）。
type DocImageCaptionOverride struct {
	// Enabled 图像描述开关（文档级显式开关；nil 段整体缺省 = 自动）
	Enabled bool `json:"enabled"`
	// Model 视觉模型（alias 或 model_name；空 = 回落默认模型表首条）
	Model string `json:"model,omitempty"`
	// Language 描述语言枚举（chinese/english/korean/russian；空 = 自动）。
	// ⤴️31.5m：parser ParseContent 仅透传 LLMClient（Python _parse 契约），
	// 语言注入缝未打通，当前落盘暂不生效——回收条件见 spec 已知偏差节
	Language string `json:"language,omitempty"`
}

// StoreConfig 向量存储 provider 配置
type StoreConfig struct {
	// Provider 存储类型：chroma（默认）/ sqlite / milvus
	Provider string `json:"provider"`
	// MilvusURI milvus 连接地址（provider=milvus 时必填）
	MilvusURI string `json:"milvus_uri"`
	// MilvusToken milvus 认证 token
	MilvusToken string `json:"milvus_token"`
}

// ChunkerConfig 切分器配置
type ChunkerConfig struct {
	// Type 切分器类型
	Type string `json:"type"`
	// ChunkSize 块大小
	ChunkSize int `json:"chunk_size"`
	// ChunkOverlap 块重叠
	ChunkOverlap int `json:"chunk_overlap"`
	// EnableParentChild 父子分块开关（31.5c：子块检索、父块回答——WeKnora
	// enable_parent_child 对齐；2026-12-29 用户拍板：解析默认 true（子块检索、
	// 父块回答），显式 false 才关闭）
	EnableParentChild bool `json:"enable_parent_child"`
	// ParentChunkSize 父块大小（默认 4096 对齐 WeKnora/业务库）
	ParentChunkSize int `json:"parent_chunk_size,omitempty"`
	// ChildChunkSize 子块尺寸（WeKnora chunkingConfig childChunkSize 对齐；
	// 0 = 未配 → 切分器回落默认 384——2026-12-14 对拍确认 WeKnora 生产链
	// 子块默认 384，此前误传 ChunkSize 作子块尺寸）
	ChildChunkSize int `json:"child_chunk_size,omitempty"`
	// Separators 递归切分分隔符集（WeKnora chunkingConfig.separators 对齐；
	// 空 = 切分器默认 ["\n\n","\n","。"）
	Separators []string `json:"separators,omitempty"`
	// TokenLimit token 上限（WeKnora tokenLimit 对齐；0 = 不启用——超限时
	// ChunkSize 按 token 预算收缩）
	TokenLimit int `json:"token_limit,omitempty"`
	// Languages 切分语言集（WeKnora languages 对齐 de/en/zh；空 = 不限定）
	Languages []string `json:"languages,omitempty"`
}

// EmbeddingEndpointConfig embedding 服务端点配置
type EmbeddingEndpointConfig struct {
	// Provider 提供方（openai/dashscope/vllm；缺省 openai 兼容协议）
	Provider string `json:"provider"`
	// ModelName 模型名称
	ModelName string `json:"model_name"`
	// BaseURL API 地址
	BaseURL string `json:"base_url"`
	// APIKey API 密钥
	APIKey string `json:"api_key"`
}

// ──────────────────────────── 枚举 ────────────────────────────
// ParseOption ParseKBConfig 可选项（注入全局默认回落源）
type ParseOption func(*parseOptions)

// ──────────────────────────── 常量 ────────────────────────────
// 默认值常量（spec §1：上限无配置回退 256MiB——2026-12-16 用户拍板有意偏离
// WeKnora MAX_FILE_SIZE_MB=50 出厂口径（对齐其 MAX_SKILL_BUNDLE_SIZE_MB=256），
// WeKnora 上限为部署期 env 可调、本侧为 KB config max_file_mb 库级可调；
// chunker 默认对齐 13.x 文本切分基线）
const (
	// defaultMaxFileMB 默认单文件上限（MB）
	defaultMaxFileMB = 256
	// defaultChunkerType 默认切分策略（31.5b WeKnora 对齐：auto=文档画像自适应，
	// 合法值 auto/heading/heuristic/recursive/legacy；旧值 text/char 兼容映射 legacy）
	defaultChunkerType = "auto"
	// defaultChunkerChunkSize 默认块大小（2026-12-19 用户拍板：全部库默认
	// base chunk 对齐 WeKnora splitter 包 DefaultChunkSize=512）
	defaultChunkerChunkSize = 512
	// defaultChunkerChunkOverlap 默认块重叠（同上拍板对齐 WeKnora
	// DefaultChunkOverlap=80，约 15%）
	defaultChunkerChunkOverlap = 80
	// defaultChunkerParentChunkSize 默认父块大小（父子分块开启时生效；对齐
	// 业务库 4096 = WeKnora parent_chunk_size 默认）
	defaultChunkerParentChunkSize = 4096
	// defaultQuestionCount 每 chunk 生成问题数默认（WK question_count 对齐）
	defaultQuestionCount = 3
	// defaultQuestionCountMax 生成问题数上限（WK 上限 10）
	defaultQuestionCountMax = 10
	// defaultRetrievalIndexType 默认检索模式（30.6c 拍板：hybrid=向量+bm25，
	// chroma_bleve/sqlite 组合存储均真支持，为通用文本库当前最优默认）
	defaultRetrievalIndexType = "hybrid"
	// defaultRetrievalTopK 默认召回量（对齐 WeKnora types/retrieval_config.go
	// DefaultRetrievalTopK=50：embedding_top_k 出厂默认 50）
	defaultRetrievalTopK = 50
	// 默认四层阈值（2026-12-18 用户拍板：向量路默认 0.15 对齐 WeKnora
	// vector_threshold 出厂默认——此前"只 topK 不设阈值"退役；keyword_threshold
	// 0.3 对齐 WeKnora；rerank_threshold 0.2 对齐 WeKnora RetrievalConfig default:0.2）
	defaultVectorThreshold  = 0.15
	defaultKeywordThreshold = 0.3
	defaultRerankThreshold  = 0.2
	// defaultRerankTopK rerank 后返回条数（31.5w 对齐 WeKnora
	// types/retrieval_config.go RerankTopK default:10）
	defaultRerankTopK = 10
	// 默认图像描述语言集（31.5m 对齐 WeKnora description_language 四枚举）
	captionLanguageChinese = "chinese"
	captionLanguageEnglish = "english"
	captionLanguageKorean  = "korean"
	captionLanguageRussian = "russian"
)

// ──────────────────────────── 全局变量 ────────────────────────────
// validCaptionLanguages 合法描述语言集合（空 = 自动，不在此列）
var validCaptionLanguages = map[string]bool{
	captionLanguageChinese: true, captionLanguageEnglish: true,
	captionLanguageKorean: true, captionLanguageRussian: true,
}

// ──────────────────────────── 导出函数 ────────────────────────────
// WithGlobalEndpoint 注入全局 embed/rerank 默认（31.5a：per-KB 未配时回落）
func WithGlobalEndpoint(embed, rerank config.GlobalEndpoint) ParseOption {
	return func(o *parseOptions) {
		o.globalEmbed = embed
		o.globalRerank = rerank
		o.globalSet = true
	}
}

// ResolveRerankEnabled 三项配齐即启用 rerank（31.5a 拍板 8：无开关概念，配置存在性即开关）
func ResolveRerankEnabled(r RerankConfig) bool {
	return r.APIKey != "" && r.BaseURL != "" && r.Model != ""
}

// ParseKBConfig 解析 config_json；空/坏 JSON 回退默认（防御性：坏配置不让管理面挂死）。
// opts 可注入全局 embed/rerank 默认（31.5a：per-KB 未配项逐项回落）。
func ParseKBConfig(raw string, opts ...ParseOption) KBConfig {
	o := &parseOptions{}
	for _, fn := range opts {
		fn(o)
	}
	// 31.5a：未显式注入全局默认时自动读取 config.yaml 顶层段（单一解析点，
	// 全部调用方——factory/worker/doc_upload——自动获得 per-KB 未配回落）
	if !o.globalSet {
		o.globalEmbed = config.GetGlobalEmbed()
		o.globalRerank = config.GetGlobalRerank()
		o.globalSet = true
	}
	// 2026-12-29 用户拍板：解析默认对齐系统业务知识库口径——父子分块默认开
	// （父块 4096）、图像描述默认显式关；显式配置逐项覆盖（enable_parent_child
	// 经指针探针区分显式 false 与段缺省）
	cfg := KBConfig{
		MaxFileMB: defaultMaxFileMB,
		Chunker: ChunkerConfig{Type: defaultChunkerType,
			ChunkSize: defaultChunkerChunkSize, ChunkOverlap: defaultChunkerChunkOverlap,
			EnableParentChild: true, ParentChunkSize: defaultChunkerParentChunkSize},
		ImageCaption: &DocImageCaptionOverride{Enabled: false},
	}
	if raw == "" {
		return applyGlobalFallback(cfg, o)
	}
	var parsed struct {
		KBConfig
		// Enhance 指针形态区分「段缺失」与「显式 false」（2026-12-10 库级增强恢复）
		Enhance *EnhanceConfig `json:"enhance"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return applyGlobalFallback(cfg, o)
	}
	if parsed.Enhance != nil {
		cfg.Enhance = *parsed.Enhance
	}
	if parsed.MaxFileMB > 0 {
		cfg.MaxFileMB = parsed.MaxFileMB
	}
	if parsed.Chunker.Type != "" {
		cfg.Chunker.Type = parsed.Chunker.Type
	}
	if parsed.Chunker.ChunkSize > 0 {
		cfg.Chunker.ChunkSize = parsed.Chunker.ChunkSize
	}
	// 31.5c：父子分块开关/父块大小——开关经下方指针探针取显式值（段缺省 =
	// 默认开，显式 false 才关）；父块大小显式 >0 覆盖默认 4096
	if parsed.Chunker.ParentChunkSize > 0 {
		cfg.Chunker.ParentChunkSize = parsed.Chunker.ParentChunkSize
	}
	if parsed.Chunker.ChildChunkSize > 0 {
		cfg.Chunker.ChildChunkSize = parsed.Chunker.ChildChunkSize
	}
	if parsed.Chunker.ChunkOverlap > 0 {
		cfg.Chunker.ChunkOverlap = parsed.Chunker.ChunkOverlap
	}
	if parsed.Embedding.Provider != "" {
		cfg.Embedding = parsed.Embedding
	}
	if parsed.Rerank != (RerankConfig{}) {
		cfg.Rerank = parsed.Rerank
	}
	if parsed.Store.Provider != "" {
		cfg.Store = parsed.Store
	}
	// 图像描述库级段（2026-12-29：段缺省 = 默认显式关，cfg 初始值已置
	// {enabled:false}；显式段整体覆盖——true 才启用）
	if parsed.ImageCaption != nil {
		cfg.ImageCaption = parsed.ImageCaption
	}
	// chunker 段指针探针：显式 0（整单不切，31.5 历史工单库）与未配回落默认的区分
	// （31.5m：retrieval/enhance 段摘除，旧 config_json 残留键由 unmarshal 容错忽略）
	if raw != "" {
		var probe struct {
			Chunker *struct {
				ChunkOverlap      *int  `json:"chunk_overlap"`
				EnableParentChild *bool `json:"enable_parent_child"`
			} `json:"chunker"`
		}
		if json.Unmarshal([]byte(raw), &probe) == nil {
			if probe.Chunker != nil {
				if probe.Chunker.ChunkOverlap != nil {
					cfg.Chunker.ChunkOverlap = *probe.Chunker.ChunkOverlap
				}
				// 2026-12-29：父子分块默认开——仅显式写入 enable_parent_child 键
				// （含 false）才覆盖默认值
				if probe.Chunker.EnableParentChild != nil {
					cfg.Chunker.EnableParentChild = *probe.Chunker.EnableParentChild
				}
			}
		}
	}
	// rerank/embedding 段：31.5a 双层配置——per-KB 显式 > 全局默认（逐项回落）
	return applyGlobalFallback(cfg, o)
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// validateCaptionLanguage 校验文档级图像描述语言枚举（非法值返回 error，
// 拒绝静默落盘坏值——对齐规则「Python Enum 校验 vs Go 裸 string」盲区教训）。
func validateCaptionLanguage(lang string) error {
	if lang == "" || validCaptionLanguages[lang] {
		return nil
	}
	return fmt.Errorf("非法的图像描述语言 %q（合法值：chinese/english/korean/russian）", lang)
}

// resolvedRetrievalDefaults 检索默认值（31.5m：原 KB config retrieval 段
// 内化为代码常量；31.5h/31.5i 拍板口径保留——向量路默认阈值 0.15 对齐 WK，
// 2026-12-18 用户拍板）
func resolvedRetrievalDefaults() RetrievalRuntime {
	return RetrievalRuntime{
		TopK:                  defaultRetrievalTopK,
		VectorThreshold:       defaultVectorThreshold,
		KeywordThreshold:      defaultKeywordThreshold,
		RerankThreshold:       defaultRerankThreshold,
		IndexType:             defaultRetrievalIndexType,
		UseGeneratedQuestions: true,
		EnableQueryExpansion:  true,              // WeKnora config.yaml enable_query_expansion: true
		RerankTopK:            defaultRerankTopK, // D-31.5w-1：对齐 WeKnora RetrievalConfig default:10
	}
}

// applyGlobalFallback per-KB 未配项逐项回落全局默认（31.5a 拍板 8）。
func applyGlobalFallback(cfg KBConfig, o *parseOptions) KBConfig {
	if !o.globalSet {
		return cfg
	}
	if cfg.Embedding.APIKey == "" {
		cfg.Embedding.APIKey = o.globalEmbed.APIKey
	}
	if cfg.Embedding.BaseURL == "" {
		cfg.Embedding.BaseURL = o.globalEmbed.BaseURL
	}
	if cfg.Embedding.ModelName == "" {
		cfg.Embedding.ModelName = o.globalEmbed.Model
	}
	if cfg.Rerank.APIKey == "" {
		cfg.Rerank.APIKey = o.globalRerank.APIKey
	}
	if cfg.Rerank.BaseURL == "" {
		cfg.Rerank.BaseURL = o.globalRerank.BaseURL
	}
	if cfg.Rerank.Model == "" {
		cfg.Rerank.Model = o.globalRerank.Model
	}
	return cfg
}
