package kbadmin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// systemKBSpec 系统库创建规格（spec §2.1 差异表）
type systemKBSpec struct {
	ID      string
	Name    string
	History bool // history=true：text 512/80 + 父子 4096（一条工单=一个 document 整单语义）
}

// ──────────────────────────── 常量 ────────────────────────────
const logComponentKBSystem = logger.ComponentGateway

// 系统内置库固定 ID（31.5 拍板 3：零配置关联，app 启动装配期幂等 upsert）
const (
	// SystemBusinessKBID 问题诊断业务知识库（用户上传文档，库级写锁）
	SystemBusinessKBID = "sys-diagnosis-business"
	// SystemHistoryKBID 历史工单知识库（SettleNode 唯一写方，全锁）
	SystemHistoryKBID = "sys-diagnosis-history"
)

// ──────────────────────────── 全局变量 ────────────────────────────
// systemKBSpecs 两个系统库规格（顺序即创建顺序）
var systemKBSpecs = []systemKBSpec{
	{ID: SystemBusinessKBID, Name: "问题诊断业务知识库", History: false},
	{ID: SystemHistoryKBID, Name: "历史工单知识库", History: true},
}

// ──────────────────────────── 导出函数 ────────────────────────────

// UpsertSystemKBs app（agentserver）启动装配期幂等创建两个系统库（31.5 拍板 3/12）：
// 首次创建（pinned+readonly/sealed+spec §2.1 参数）；已存在则做 embedding 指纹对比
// （config.yaml 当前 embedding vs 库内 config_json），不一致触发全量重解析
// （进度经既有 kb.task.progress 事件面推送界面）；rerank 段变更不触发重建（查询期动作）。
func (d *Domain) UpsertSystemKBs(ctx context.Context) error {
	ge := config.GetGlobalEmbed()
	for _, spec := range systemKBSpecs {
		if err := d.upsertOneSystemKB(ctx, spec, ge); err != nil {
			return fmt.Errorf("系统库 %s upsert 失败: %w", spec.ID, err)
		}
	}
	return nil
}

// ──────────────────────────── 导出函数 ────────────────────────────
// NewIntegrationDomain 集成测试装配入口（生产路径 = server handle_kb getKBDomain；
// 同款参数：SQLite 台账 + 工厂 collection 目录）。
func NewIntegrationDomain(dataDir string) (*Domain, error) {
	store, err := OpenStore(dataDir + "/kbadmin/kbadmin.db")
	if err != nil {
		return nil, err
	}
	return NewDomain(store, NewRetrievalKBFactory(dataDir+"/kbadmin/collections"))
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// embedFingerprint embedding 指纹：model+base_url hash（api_key 不参与——换 key
// 不改变向量语义空间，不触发重建；31.5 拍板 12）
func embedFingerprint(model, baseURL string) string {
	h := sha256.Sum256([]byte(model + "\x00" + baseURL))
	return hex.EncodeToString(h[:8])
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// upsertOneSystemKB 单库 upsert：创建或指纹对比重建
func (d *Domain) upsertOneSystemKB(ctx context.Context, spec systemKBSpec, ge config.GlobalEndpoint) error {
	kb, err := d.KB.Get(spec.ID)
	if err != nil {
		// 不存在 → 创建
		return d.createSystemKB(ctx, spec)
	}
	// 已存在 → 指纹对比（库内解析出的配置 vs 系统默认，2026-12-14 扩展：
	// embedding 段 + enhance/caption 开关段——改开关须触发全量重解析才生效。
	// 2026-12-19 扩展：chunker 段——切分参数变更同样须全量重解析，否则存量
	// 系统库永远停在旧 seed）
	cfg := ParseKBConfig(kb.ConfigJSON)
	if embedFingerprint(cfg.Embedding.ModelName, cfg.Embedding.BaseURL) ==
		embedFingerprint(ge.Model, ge.BaseURL) &&
		toggleFingerprint(cfg) == specToggleFingerprint(spec) &&
		reflect.DeepEqual(cfg.Chunker, specChunkerConfig(spec)) {
		return nil // 指纹一致 → 跳过（幂等）
	}
	logger.Warn(logComponentKBSystem).
		Str("kb_id", spec.ID).
		Str("old_model", cfg.Embedding.ModelName).
		Str("new_model", ge.Model).
		Msg("system kb fingerprint changed, triggering full re-embed")
	return d.rebuildSystemKB(ctx, spec)
}

// specChunkerConfig 系统库期望切分配置（与 systemKBConfigJSON 保持一致；
// 含 Separators slice，比较走 reflect.DeepEqual）
func specChunkerConfig(spec systemKBSpec) ChunkerConfig {
	return ParseKBConfig(systemKBConfigJSON(spec)).Chunker
}

// toggleFingerprint 库内 enhance/image_caption 开关指纹（改动应触发重建）
func toggleFingerprint(cfg KBConfig) string {
	capOff := cfg.ImageCaption != nil && !cfg.ImageCaption.Enabled
	return fmt.Sprintf("enhance=%v,caption_off=%v", cfg.Enhance.Enabled, capOff)
}

// specToggleFingerprint 系统库期望开关指纹（与 systemKBConfigJSON 保持一致：
// 业务库全关、历史库问题生成开；2026-12-29 拍板后 image_caption 解析默认
// 显式关——历史库段缺省同样落 caption_off=true，无段也一致）
func specToggleFingerprint(spec systemKBSpec) string {
	if spec.History {
		return "enhance=true,caption_off=true"
	}
	return "enhance=false,caption_off=true"
}

// createSystemKB 首次创建：固定参数 config_json + Pinned/Readonly/Sealed 标记
func (d *Domain) createSystemKB(ctx context.Context, spec systemKBSpec) error {
	cfgJSON := systemKBConfigJSON(spec)
	// 库类型 document（2026-12-10 用户拍板）：检索面走 SimpleKB 纯文本
	// （hybrid+rerank，无图扩展）——FAQ/业务知识问答场景图扩展无增益且引入
	// 噪声；settle 三元组沉淀链不受影响（写侧经 CreateKnowledgeBaseForSettle
	// 显式 graph 构造，不读库行类型，Lookup/实体去重/边 hit_count 照常）
	kb, err := d.KB.Create(ctx, spec.ID, spec.Name, "document", cfgJSON, "")
	if err != nil {
		return err
	}
	kb.Pinned = true
	kb.Readonly = true
	kb.Sealed = spec.History
	if _, err := d.KB.Update(kb); err != nil {
		return err
	}
	logger.Info(logComponentKBSystem).
		Str("kb_id", spec.ID).
		Str("name", spec.Name).
		Msg("system kb created")
	return nil
}

// rebuildSystemKB 指纹不一致：改写 config_json 为系统默认 + RefreshConfig +
// 全量重解析（复用 SetConfig 同款链路；文档解析任务由既有 worker 池执行，
// 进度经 ProgressSink/kb.task.progress 推送界面——拍板 12"重建中"推送）
func (d *Domain) rebuildSystemKB(ctx context.Context, spec systemKBSpec) error {
	kb, err := d.KB.Get(spec.ID)
	if err != nil {
		return err
	}
	cfgJSON := systemKBConfigJSON(spec)
	kb.ConfigJSON = cfgJSON
	kb.UpdatedAt = time.Now().Unix()
	if _, err := d.KB.Update(kb); err != nil {
		return err
	}
	d.KB.RefreshConfigFactory(spec.ID, cfgJSON)
	// 全量重解析：逐 doc 建任务（复用 DocService.List/Reparse，避依赖倒挂）
	docs, err := d.Doc.List(spec.ID, "")
	if err != nil {
		return err
	}
	for i := range docs {
		if docs[i].ParseStatus == "processing" || docs[i].ParseStatus == "pending" {
			continue // 解析进行中跳过（SetConfig 同款守卫）
		}
		if _, err := d.Doc.Reparse(docs[i].ID, nil); err != nil {
			logger.Warn(logComponentKBSystem).
				Str("kb_id", spec.ID).
				Str("doc_id", docs[i].ID).
				Err(err).
				Msg("system kb re-embed doc submit failed")
		}
	}
	logger.Info(logComponentKBSystem).
		Str("kb_id", spec.ID).
		Int("doc_count", len(docs)).
		Msg("system kb re-embed triggered")
	return nil
}

// systemKBConfigJSON 系统库默认参数（spec §2.1 差异表；embedding/rerank 段留空——
// ParseKBConfig 自动回落 config.yaml 全局段，实现"跟随全局默认"）
func systemKBConfigJSON(spec systemKBSpec) string {
	// store 段不写：ParseKBConfig 空 provider 回落 chroma（ChromaBleveStore，
	// 进程内 PersistentClient 本地落盘，30.6b 组合 store；2026-12-05 用户裁决
	// 回退——sqlite 增补理由"chroma 需外部服务"不成立，chroma 本地嵌入式）
	cfg := map[string]any{
		// 31.5b：业务库切分策略 auto（WeKnora 文档画像自适应：标题/启发式/递归
		// Tier 链——word 标题/md 结构文档走 heading 感知切分）。2026-12-10 用户
		// 拍板：业务库开父子分块（parent_chunk_size 省略 → 默认 4096 对齐 WeKnora）。
		// 2026-12-19 用户拍板：全部库默认 base chunk 对齐 WeKnora 512/80
		// （chunk_size 500→512、chunk_overlap 50→80；父子开启时 chunk_size
		// 架空——子块回落 child_chunk_size 默认 384，与 WeKnora 同款）
		"chunker": map[string]any{
			"type": "auto", "chunk_size": 512, "chunk_overlap": 80,
			"enable_parent_child": true, "parent_chunk_size": 4096,
		},
		"embedding": map[string]any{},
		"rerank":    map[string]any{},
		// 问题生成（2026-12-14 用户拍板：业务库默认关闭——对齐 WeKnora
		// question_generation_config 默认 null；历史库保持 2026-12-10 拍板开启）。
		// Model 留空回落 models.defaults is_default 条目
		"enhance": map[string]any{
			"enabled": false, "question_count": 3,
		},
	}
	if !spec.History {
		// 图像描述（2026-12-14 用户拍板：业务库默认显式关闭；2026-12-29 拍板
		// 后解析默认已是显式关，此段保留为显式声明）。历史库段缺省同样落
		// 解析默认 {enabled:false}（nil=自动语义已随默认值拍板退役）
		cfg["image_caption"] = map[string]any{
			"enabled": false,
		}
	}
	if spec.History {
		// 历史工单库切分定稿（31.5x）：父子分块——子块 512 精确匹配、父块
		// 4096 承载整单全文（原 4000/0 整单不切的"全文一次带进上下文"语义
		// 由父块回捞承接）；保持 text 型不用 auto（多父块概率高，一单一父块
		// 语义破裂）；一条工单=一个 document 不变。2026-12-19 用户拍板：
		// base chunk 对齐 WeKnora 512/80（overlap 50→80；父子开启时
		// chunk_size 架空——子块回落 child_chunk_size 默认 384）
		cfg["chunker"] = map[string]any{
			"type": "text", "chunk_size": 512, "chunk_overlap": 80,
			"enable_parent_child": true, "parent_chunk_size": 4096,
		}
		// 历史库问题生成维持 2026-12-10 拍板开启（案例归档经 enhance 段
		// 一次 LLM 调用锚首子块）——业务库默认关闭不影响历史库
		cfg["enhance"] = map[string]any{
			"enabled": true, "question_count": 3,
		}
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return "{}"
	}
	return string(data)
}
