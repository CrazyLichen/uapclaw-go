package kbadmin

// ──────────────────────────── 结构体 ────────────────────────────

// KBInfo 知识库元数据（kb_info，一行一 KB）
type KBInfo struct {
	// ID 知识库唯一标识
	ID string `gorm:"primaryKey;size:64" json:"id"`
	// Name 名称
	Name string `gorm:"size:255;not null" json:"name"`
	// Description 描述（可 AI 生成，WeKnora generated_profile 对应物）
	Description string `gorm:"size:2048" json:"description"`
	// Type 库类型：document / graph（MultiKB 以聚合配置表达）
	Type string `gorm:"size:32;not null;default:document" json:"type"`
	// ConfigJSON embedding 模型、chunker 类型/参数、检索默认参数、生成问题开关
	ConfigJSON string `gorm:"type:text" json:"config_json"`
	// FolderPath 文件夹树路径
	FolderPath string `gorm:"size:1024" json:"folder_path"`
	// Pinned 是否置顶
	Pinned bool `gorm:"not null;default:false" json:"pinned"`
	// Readonly 库级写锁（31.5 系统库）：拒 update/delete/pin/move/set_config/generate_profile
	Readonly bool `gorm:"not null;default:false" json:"readonly"`
	// Sealed 全锁（31.5 历史工单库形态）：额外拒文档/分块写；唯一写方为 SettleNode 直写管线
	Sealed bool `gorm:"not null;default:false" json:"sealed"`
	// CreatedAt 创建时间（Unix 秒）
	CreatedAt int64 `gorm:"not null" json:"created_at"`
	// UpdatedAt 更新时间（Unix 秒）
	UpdatedAt int64 `gorm:"not null" json:"updated_at"`
}

// TableName 表名
func (KBInfo) TableName() string { return "kb_info" }

// KBTag 库标签（WeKnora tag 实体对齐：KB 内唯一命名，上传时指派给文档）
type KBTag struct {
	// ID 标签唯一标识
	ID string `gorm:"primaryKey;size:64" json:"id"`
	// KBID 归属知识库
	KBID string `gorm:"index;size:64;not null" json:"kb_id"`
	// Name 标签名（同 KB 内唯一）
	Name string `gorm:"size:128;not null" json:"name"`
	// Color 展示色（WeKnora tag color；空 = 默认）
	Color string `gorm:"size:32" json:"color"`
	// CreatedAt 创建时间（Unix 秒）
	CreatedAt int64 `gorm:"not null" json:"created_at"`
}

// TableName 表名
func (KBTag) TableName() string { return "kb_tag" }

// KBDoc 文档元数据（kb_doc，一行一文档）
type KBDoc struct {
	// ID 文档唯一标识
	ID string `gorm:"primaryKey;size:64" json:"id"`
	// KBID 归属知识库
	KBID string `gorm:"index;size:64;not null" json:"kb_id"`
	// FileName 文件名
	FileName string `gorm:"size:512;not null" json:"file_name"`
	// Title 文档标题（对齐 WeKnora Knowledge.Title：file 上传与 FileName 同值；
	// URL 导入=网页 <title> 抽取；空回退 FileName——buildDocumentHeader/
	// 索引文本/rerank passage 消费）
	Title string `gorm:"size:512" json:"title,omitempty"`
	// FolderPath 文档夹路径
	FolderPath string `gorm:"size:1024" json:"folder_path"`
	// ParseStatus 解析状态：pending/processing/completed/failed/cancelled
	ParseStatus string `gorm:"size:32;not null;default:pending;index" json:"parse_status"`
	// StagesJSON 阶段明细（parsing/chunking/embedding/extracting 各阶段起止与失败信息）
	StagesJSON string `gorm:"type:text" json:"stages_json"`
	// LastActivityAt 最后活动时间（停滞判定）
	LastActivityAt int64 `gorm:"not null;default:0" json:"last_activity_at"`
	// StallState 停滞标记：normal / suspected_stalled
	StallState string `gorm:"size:32;not null;default:normal" json:"stall_state"`
	// ErrorMsg 失败原因
	ErrorMsg string `gorm:"size:4096" json:"error_msg"`
	// RetryCount 重试计数
	RetryCount int `gorm:"not null;default:0" json:"retry_count"`
	// Summary AI 摘要
	Summary string `gorm:"size:8192" json:"summary"`
	// TagsJSON AI 标签
	TagsJSON string `gorm:"type:text" json:"tags_json"`
	// TagIDsJSON 上传时指派的库标签 ID 集（WeKnora tag_ids 对齐；JSON 数组）
	TagIDsJSON string `gorm:"type:text" json:"tag_ids_json"`
	// SummaryState 摘要子项状态：none/succeeded/failed（失败降级不阻塞 completed）
	SummaryState string `gorm:"size:32;not null;default:none" json:"summary_state"`
	// TagsState 标签子项状态：none/succeeded/failed
	TagsState string `gorm:"size:32;not null;default:none" json:"tags_state"`
	// QuestionsState 生成问题子项状态：none/succeeded/failed
	QuestionsState string `gorm:"size:32;not null;default:none" json:"questions_state"`
	// MetaJSON 格式/大小/页数
	MetaJSON string `gorm:"type:text" json:"meta_json"`
	// ContentHash 内容哈希（同 KB 重复上传冲突判据）
	ContentHash string `gorm:"size:128;index" json:"content_hash"`
	// CreatedAt 创建时间（Unix 秒）
	CreatedAt int64 `gorm:"not null" json:"created_at"`
	// UpdatedAt 更新时间（Unix 秒）
	UpdatedAt int64 `gorm:"not null" json:"updated_at"`
}

// TableName 表名
func (KBDoc) TableName() string { return "kb_doc" }

// KBChunkMeta 分块管理元数据（kb_chunk_meta，一行一分块；chunk 本体在向量库）
type KBChunkMeta struct {
	// ID 分块唯一标识（= 向量库 chunk_id）
	ID string `gorm:"primaryKey;size:64" json:"id"`
	// DocID 归属文档
	DocID string `gorm:"index;size:64;not null" json:"doc_id"`
	// KBID 归属知识库
	KBID string `gorm:"index;size:64;not null" json:"kb_id"`
	// ChunkType 类型：text / parent_text / image_ocr / image_caption /
	// generated_question（31.5r 对齐 WeKnora 枚举：parent→parent_text））
	ChunkType string `gorm:"size:32;not null;default:text" json:"chunk_type"`
	// Enabled 启停开关（检索侧过滤）
	Enabled bool `gorm:"not null;default:true" json:"enabled"`
	// Revision 乐观锁版本号
	Revision int64 `gorm:"not null;default:1" json:"revision"`
	// ContentHash 内容哈希
	ContentHash string `gorm:"size:128" json:"content_hash"`
	// LocatorsJSON 原文定位（pdf 页码+bbox / docx 段落号 / 字符区间；30.3 回填写入链）
	LocatorsJSON string `gorm:"type:text" json:"locators_json"`
	// QuestionsJSON 生成问题列表及 embedding 存储状态（30.4 回填）
	QuestionsJSON string `gorm:"type:text" json:"questions_json"`
	// StepsJSON 分块已完成处理步骤键集（2026-12-11 用户拍板：只标成功不标失败，
	// 单块失败不影响整体）——JSON 数组，键域：embed=已向量化 / gq=问题生成成功 /
	// triple=图抽取产出三元组。写入点：embedStep 批量成功后 / enhanceQuestions
	// 单块成功后 / tripleStep 按三元组 chunk_id 归集
	StepsJSON string `gorm:"type:text" json:"steps_json"`
	// ChunkIndex 文档内序号（31.5j 现场乱序修复：分块列表/合并视图按此排序；
	// 旧行 0 值 tie 落 rowid 序——重解析后归位）
	ChunkIndex int `gorm:"not null;default:0" json:"chunk_index"`
	// ParentChunkID 父块标识（31.5c 父子分块：子块指向父块；父块为空）
	ParentChunkID string `gorm:"index;size:64" json:"parent_chunk_id,omitempty"`
	// PreChunkID 前一父块（父块链表，检索回捞上下文扩展用）
	PreChunkID string `gorm:"size:64" json:"pre_chunk_id,omitempty"`
	// NextChunkID 后一父块（父块链表）
	NextChunkID string `gorm:"size:64" json:"next_chunk_id,omitempty"`
	// Content chunk 正文（31.5r 对齐 WeKnora chunks.Content——全块落台账，
	// 正文真相源收敛 SQLite；31.5c 时代"父块专用"语义废止）
	Content string `gorm:"type:text" json:"content,omitempty"`
	// SourceContent parser 原文（31.5r 对齐 WeKnora SourceContent——首次入库
	// 时=Content，编辑不覆盖；编辑 diff 基线）
	SourceContent string `gorm:"type:text" json:"source_content,omitempty"`
	// ContextHeader markdown 标题面包屑（31.5r 对齐 WeKnora ContextHeader——
	// 索引输入重建用；从向量 metadata 移入列）
	ContextHeader string `gorm:"type:text" json:"context_header,omitempty"`
	// StartAt 正文起始字符偏移（31.5r 对齐 WeKnora StartAt——CharRange locator
	// 区间，无则 0）
	StartAt int `gorm:"not null;default:0" json:"start_at,omitempty"`
	// EndAt 正文结束字符偏移（半开）
	EndAt int `gorm:"not null;default:0" json:"end_at,omitempty"`
	// ImageInfo 图片信息 JSON（31.5r 对齐 WeKnora ImageInfo——path/caption/
	// ocr/page_no/bbox；image 子 chunk 填写）
	ImageInfo string `gorm:"type:text" json:"image_info,omitempty"`
	// MetadataJSON 通用 metadata（31.5r 对齐 WeKnora Metadata——kind 等自由键；
	// questions 仍走专用 QuestionsJSON 列，登记差异）
	MetadataJSON string `gorm:"type:text" json:"metadata_json,omitempty"`
	// IndexStatus 索引同步状态：ready/processing/failed（31.5r 对齐 WeKnora
	// IndexStatus——chunkStep 写 ready，编辑链 processing→ready）
	IndexStatus string `gorm:"size:32;not null;default:ready" json:"index_status"`
	// CreatedAt 创建时间（Unix 秒）
	CreatedAt int64 `gorm:"not null" json:"created_at"`
	// UpdatedAt 更新时间（Unix 秒）
	UpdatedAt int64 `gorm:"not null" json:"updated_at"`
}

// TableName 表名
func (KBChunkMeta) TableName() string { return "kb_chunk_meta" }

// KBChunkRevision 分块编辑历史（kb_chunk_revision，一行一版本）
type KBChunkRevision struct {
	// ID 版本记录唯一标识
	ID string `gorm:"primaryKey;size:64" json:"id"`
	// ChunkID 分块标识
	ChunkID string `gorm:"index;size:64;not null" json:"chunk_id"`
	// Revision 版本号（与 KBChunkMeta.Revision 对齐）
	Revision int64 `gorm:"not null" json:"revision"`
	// ContentJSON 该版本 chunk 内容快照（diff/回滚数据源）
	ContentJSON string `gorm:"type:text;not null" json:"content_json"`
	// CreatedAt 创建时间（Unix 秒）
	CreatedAt int64 `gorm:"not null" json:"created_at"`
}

// TableName 表名
func (KBChunkRevision) TableName() string { return "kb_chunk_revision" }

// KBTask 解析任务状态机（kb_task，一行一任务）
type KBTask struct {
	// ID 任务唯一标识
	ID string `gorm:"primaryKey;size:64" json:"id"`
	// DocID 目标文档
	DocID string `gorm:"index;size:64;not null" json:"doc_id"`
	// KBID 归属知识库
	KBID string `gorm:"index;size:64;not null" json:"kb_id"`
	// Status 状态：pending/processing/completed/failed/cancelled
	Status string `gorm:"size:32;not null;default:pending;index" json:"status"`
	// Progress 进度 0-100
	Progress int `gorm:"not null;default:0" json:"progress"`
	// StageDesc 当前阶段描述
	StageDesc string `gorm:"size:255" json:"stage_desc"`
	// CancelReason 取消原因（server_restart 等）
	CancelReason string `gorm:"size:255" json:"cancel_reason"`
	// CreatedAt 创建时间（Unix 秒）
	CreatedAt int64 `gorm:"not null" json:"created_at"`
	// StartedAt 开始时间（Unix 秒）
	StartedAt int64 `gorm:"not null;default:0" json:"started_at"`
	// FinishedAt 结束时间（Unix 秒）
	FinishedAt int64 `gorm:"not null;default:0" json:"finished_at"`
}

// TableName 表名
func (KBTask) TableName() string { return "kb_task" }
