package intent

// ──────────────────────────── 导入 ────────────────────────────

import (
	"context"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"math"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/llmjson"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/embedding"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// AliasMatch 漏斗①：归一化（TrimSpace/小写/空白折叠）后与清单 name/aliases
// 全等比对（库内聚合条目 name 直接入参即可）。子串不命中——模糊交漏斗②
// 语义兜底（spec 31.3 §5：确定性匹配先行，零成本零误判）。
func AliasMatch(text string, comps []diagstate.ComponentConfig) (string, bool) {
	normalized := strings.ToLower(diagstate.NormalizeText(text))
	if normalized == "" {
		return "", false
	}
	for _, c := range comps {
		if strings.ToLower(diagstate.NormalizeText(c.Name)) == normalized {
			return c.Name, true
		}
		for _, alias := range c.Aliases {
			if strings.ToLower(diagstate.NormalizeText(alias)) == normalized {
				return c.Name, true
			}
		}
	}
	return "", false
}

// CosineSimilarity 余弦相似度（零向量返回 0）。
func CosineSimilarity(a, b []float64) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += a[i] * b[i]
		na += a[i] * a[i]
		nb += b[i] * b[i]
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

// EmbeddingMatch 漏斗②：text 向量与组件预缓存向量逐个 cosine，
// top1 ≥ cfg.MatchThreshold 且 (top1−top2) ≥ cfg.MatchMargin 才采信；
// 间距不足 = 歧义不判（abstain，业界 triage 惯例）。
// emb 为知识库域同源 embedder（31.9 装配传入，向量空间一致性——spec §5）；
// vecs 为聚合清单预计算向量缓存（键=组件 name）。emb/vecs 缺失或计算失败
// → 不判（abstain）。
// 每次判定写结构化判分日志（top1/top2 与查询摘要）——真实库阈值校准依据
// （spec §5 校准纪律：0.80/0.10 仅冷启动默认，不拍脑袋固化）。
func EmbeddingMatch(ctx context.Context, text string, comps []diagstate.ComponentConfig, vecs map[string][][]float64,
	emb embedding.BaseEmbedding, cfg diagstate.FunnelConfig) (string, float64, float64, bool) {
	if emb == nil || len(vecs) == 0 {
		logger.Debug(logComponent).Msg("embedding match skipped: embedder or vectors missing")
		return "", 0, 0, false
	}
	qv, err := emb.EmbedQuery(ctx, text)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("embedding match query failed")
		return "", 0, 0, false
	}
	scores := make([]float64, len(comps))
	best := -1
	top1, top2 := -1.0, -1.0
	for i, c := range comps {
		protos := vecs[c.Name]
		if len(protos) == 0 {
			continue
		}
		// max 聚合：与集合内所有原型取最大 cosine（平均会被不相关话术稀释，
		// 2026-11-30 勘误②）
		protoBest := -1.0
		for _, p := range protos {
			if s := CosineSimilarity(qv, p); s > protoBest {
				protoBest = s
			}
		}
		scores[i] = protoBest
		switch {
		case scores[i] > top1:
			top2 = top1
			top1 = scores[i]
			best = i
		case scores[i] > top2:
			top2 = scores[i]
		}
	}
	digest := diagstate.NormalizeText(text)
	if len(digest) > 20 {
		digest = digest[:20]
	}
	logger.Info(logComponent).
		Str("query_digest", digest).
		Float64("top1", top1).
		Float64("top2", top2).
		Msg("funnel embedding scores")
	if best < 0 || top1 < cfg.MatchThreshold || top1-top2 < cfg.MatchMargin {
		return "", top1, top2, false
	}
	return comps[best].Name, top1, top2, true
}

// ──────────────────────────── 结构体（追加段）────────────────────────────

// FunnelRuntime 漏斗运行时上下文（31.9 图装配注入）：静态+聚合清单、预计算
// 向量、知识库同源 embedder、阈值配置。nil 或字段缺省时节点只走漏斗①。
type FunnelRuntime struct {
	// Components 合并清单（静态配置 + 库内聚合去重）
	Components []diagstate.ComponentConfig
	// Vecs 原型向量预计算缓存（键=组件 name，值=原型向量集合：库内案例表象向量
	// 随 SettleNode 沉淀自然生长 + 静态 description 向量；聚合清单时一次性算完。
	// 2026-11-30 勘误②：比较对象从"组件描述单向量"改为原型集合取 max——业界
	// semantic-router 零样本实践，一条原型命中即算命中；description 话术纪律：
	// 写典型问题场景话术而非职责文档腔）
	Vecs map[string][][]float64
	// Embedder 知识库域同源 embedder（向量空间一致性）
	Embedder embedding.BaseEmbedding
	// FunnelCfg 阈值配置
	FunnelCfg diagstate.FunnelConfig
	// HintInvoker 漏斗③ LLM 结构化抽取调用缝（31.9 装配注入，symptom→JSON 输出；
	// nil 时跳过漏斗③）。注入缝而非窄接口：真实 LLM 客户端由装配侧构造传入
	//（questioner D-24-7 testInvoker 同款先例，Python 所无）。
	HintInvoker func(symptom string) (output string, ok bool)
}

// ──────────────────────────── 导出函数（追加段）────────────────────────────

// MergeUserInput 恢复输入归并（spec 31.3 §6；点卡应答与裸聊天文本收敛同一入口，
// 节点不感知入口差异——形态拆分在 ExtractUserAnswer 完成这里只收文本段）：
// 每段先漏斗①精确匹配；未中 → 漏斗②（funnel 非 nil 且 embedder 可用时）；
// 仍未中 → 追加 Extras（宁多勿丢）。返回是否发生变更。
// ctx 透传节点取消信号到漏斗② embedding 调用（2026-11-30 ctx 透传修复收口）。
func MergeUserInput(ctx context.Context, st *diagstate.DiagnosisState, texts []string, comps []diagstate.ComponentConfig, funnel *FunnelRuntime) bool {
	changed := false
	for _, text := range texts {
		if strings.TrimSpace(diagstate.NormalizeText(text)) == "" {
			continue
		}
		// 漏斗①：别名精确匹配
		if name, ok := AliasMatch(text, comps); ok {
			st.Features.Component = name
			changed = true
			continue
		}
		// 漏斗②：embedding 近邻 → 仅记"②候选"，须与③交叉验证一致才采信
		//（2026-11-30 勘误①：②单独高分不采信——弱相似误归属会污染路由键/沉淀键；
		// 业界 DST 两阶段：先意图判定③、后槽位采信。③不可用/抽不出/不一致 →
		// abstain → 文本进 Extras 宁多勿丢）
		if funnel != nil && funnel.Embedder != nil {
			if name, _, _, ok := EmbeddingMatch(ctx, text, funnel.Components, funnel.Vecs,
				funnel.Embedder, funnel.FunnelCfg); ok {
				hint, hit := invokeComponentHint(funnel, text)
				if hit && hint == name {
					st.Features.Component = name
					changed = true
					continue
				}
				logger.Info(logComponent).
					Str("candidate", name).
					Bool("hint_hit", hit).
					Msg("funnel2 candidate rejected: no cross validation with hint")
			}
		}
		// 兜底：自由文本并入 Extras（宁多勿丢）
		st.Features.Extras = append(st.Features.Extras, diagstate.NormalizeText(text))
		changed = true
	}
	return changed
}

// ParseComponentHint 漏斗③解析（spec 31.3 §5）：LLM 从 Symptom 抽"疑似组件
// 提及"，输出走 llmjson 修复链；仅 explicit=true 且名字非空时返回名字——
// 清单外提及**不采信**为 Component，只作中断卡文案提示（abstain 哲学）。
// explicit 按字符串收（LLM 布尔输出易漂移 true/True/true，统一字符串判定；
// 偏差 D-31.3-4，回收条件=换结构化输出 API）。
func ParseComponentHint(modelOutput string) (string, bool) {
	m, ok := llmjson.ParseLLMJSON(llmjson.ExtractJSON(modelOutput))
	if !ok {
		return "", false
	}
	repaired := llmjson.SchemaRepair(m, map[string]llmjson.SchemaFieldType{
		"mentioned_component": llmjson.FieldString,
		"explicit":            llmjson.FieldString,
	})
	if repaired["explicit"] != "true" {
		return "", false
	}
	name := strings.TrimSpace(repaired["mentioned_component"].(string))
	if name == "" {
		return "", false
	}
	return name, true
}

// invokeComponentHint 漏斗③调用（HintInvoker 注入缝，31.9 装配侧把
// Symptom+用户文本拼好传入；nil → 不命中）。
func invokeComponentHint(funnel *FunnelRuntime, text string) (string, bool) {
	if funnel.HintInvoker == nil {
		return "", false
	}
	return funnel.HintInvoker(text)
}
