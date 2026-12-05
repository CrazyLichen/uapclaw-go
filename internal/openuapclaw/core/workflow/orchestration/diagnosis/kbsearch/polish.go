package kbsearch

// polish.go 历史案例结论润色（31.5y）：多条案例合并润色为带 [n] 位置编号的
// 排查建议（WeKnora 多源合并范本——编号代码层生成映射 doc_id，不存在集合外
// 引用）；单案例润色结果按 `doc_id + sha256(案例文本)` 缓存（重放幂等——
// 同案例同文本不重复 LLM）。LLM 不可用/降级失败 → 回落 top1 整段文本
// （既有确定性路径零行为变更）。Solution 字段承载，不新增结论字段。
// 对应 Python 代码：无（诊断沉淀输出侧新增能力，上游无对应物）。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

const logComponentPolish = logger.ComponentAgentCore

// ──────────────────────────── 常量 ────────────────────────────

// polishPrompt 单案例润色提示词（D-31.5y-1：诊断输出自有提示词；单案例
// 粒度——合并编号由代码层生成，LLM 不产出引用标记）。
// 2026-12-05 业界对齐升级（incident-response/runbook 提示词共性）：
// 忠实原文不发明事实 + 固定三段结构（根因→关键动作→验证）+ 不确定性显式
// （"疑似"标记而非自信断言）+ 动作具体可执行 + 硬长度约束。
const polishPrompt = `你是工单排查助手。基于下面的历史案例，输出一条简明排查建议，供现场人员直接执行。

要求：
1. 忠于案例原文：只使用案例中出现的事实，不得补充案例外的原因或步骤；案例未覆盖的点直接省略。
2. 结构固定三段，用分号连接不换行：根因 → 关键动作 → 验证方式。案例缺验证方式时省略该段；根因不明确时写"疑似<最可能根因>"，不要断言。
3. 动作必须具体可执行：指明检查对象与操作方式，不写"检查配置"这类空泛指令。
4. 总长不超过 100 字；不输出编号、引用标记、前后缀说明或客套语。

历史案例：
`

// ──────────────────────────── 结构体 ────────────────────────────

// CasePolishCache 润色缓存（doc_id+hash 键；实现=kbadmin 案例台账 metadata_json
// 自由键——31.5x enrich 自由键通道自动回灌检索面）
type CasePolishCache interface {
	// GetPolish 缓存读取（hash 匹配才返回——文本变更自动失效）
	GetPolish(ctx context.Context, docID, hash string) (string, bool)
	// PutPolish 缓存写入（失败降级不阻断——缓存是优化不是闸门）
	PutPolish(ctx context.Context, docID, hash, text string) error
}

// PolishRuntime 润色运行时（invoke 缝形态与 ExtractRuntime 同款；nil invoke =
// 不可用 → buildProposal 走既有确定性路径）
type PolishRuntime struct {
	// invoke LLM 调用缝（单案例粒度）
	invoke func(ctx context.Context, prompt string) (string, error)
	// cache 润色缓存（nil = 不缓存——每次重算）
	cache CasePolishCache
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewPolishRuntime 装配构造（guidance/extract 同款 Invoke 形态）。
func NewPolishRuntime(model *llm.Model, cache CasePolishCache) *PolishRuntime {
	if model == nil {
		logger.Warn(logComponentPolish).Msg("polish runtime disabled: model not available")
		return &PolishRuntime{cache: cache}
	}
	return &PolishRuntime{cache: cache, invoke: func(ctx context.Context, prompt string) (string, error) {
		msg := llmschema.NewUserMessage(prompt)
		resp, err := model.Invoke(ctx, model_clients.NewMessagesParam(msg))
		if err != nil {
			return "", err
		}
		if resp == nil {
			return "", fmt.Errorf("polish invoke: nil response")
		}
		return resp.Content.Text(), nil
	}}
}

// NewPolishRuntimeWithInvoke 注入缝构造（测试/装配）。
func NewPolishRuntimeWithInvoke(fn func(ctx context.Context, prompt string) (string, error),
	cache CasePolishCache) *PolishRuntime {
	return &PolishRuntime{invoke: fn, cache: cache}
}

// Merge 多案例合并润色（31.5y 润色主入口）：逐案例润色（缓存优先）→ 位置
// 编号合并（[n] 由代码层生成映射 doc_id——集合外引用不可能出现）。任一案例
// 润色失败降级用原文；整体失败/输入空 → ok=false（调用方回落确定性 proposal）。
func (p *PolishRuntime) Merge(ctx context.Context, res []common.RetrievalResult) (string, bool) {
	if p == nil || p.invoke == nil || len(res) == 0 {
		return "", false
	}
	type item struct {
		docID  string
		text   string
		header string
	}
	items := make([]item, 0, len(res))
	seen := map[string]bool{}
	for _, r := range res {
		docID := r.DocID
		if docID == "" {
			docID, _ = r.Metadata["doc_id"].(string)
		}
		if docID == "" || seen[docID] {
			continue // 无主键/重复案例跳过（编号必须稳定映射 doc_id）
		}
		seen[docID] = true
		header, _ := r.Metadata["title"].(string)
		if header == "" {
			header = docID[:8]
		}
		items = append(items, item{docID: docID, text: r.Text, header: header})
	}
	if len(items) == 0 {
		return "", false
	}

	var b strings.Builder
	ok := 0
	for i, it := range items {
		seg, cached := p.polishOne(ctx, it.docID, it.text)
		if seg == "" {
			seg = strings.TrimSpace(it.text) // 润色失败降级原文（截断由调用方语义承载）
		} else {
			ok++
		}
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "%d. [%s] %s", i+1, it.header, seg)
		_ = cached
	}
	_ = ok
	logger.Info(logComponentPolish).
		Int("cases", len(items)).
		Int("polished", ok).
		Msg("polish merged")
	return b.String(), true
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// polishOne 单案例润色（缓存优先；hash=案例文本 sha256）
func (p *PolishRuntime) polishOne(ctx context.Context, docID, text string) (seg string, cached bool) {
	hash := polishHash(text)
	if p.cache != nil {
		if v, hit := p.cache.GetPolish(ctx, docID, hash); hit && v != "" {
			return v, true
		}
	}
	out, err := p.invoke(ctx, polishPrompt+text)
	if err != nil {
		logger.Warn(logComponentPolish).Err(err).
			Str("event_type", "LLM_CALL_ERROR").
			Str("method", "PolishOne").
			Str("doc_id", docID).
			Msg("polish invoke failed, fallback raw text")
		return "", false
	}
	seg = strings.TrimSpace(out)
	if seg == "" {
		return "", false
	}
	if p.cache != nil {
		if perr := p.cache.PutPolish(ctx, docID, hash, seg); perr != nil {
			logger.Warn(logComponentPolish).Err(perr).
				Str("doc_id", docID).
				Msg("polish cache put failed, skip")
		}
	}
	return seg, false
}

// polishHash 案例文本内容指纹（sha256 前 16 字节 hex——与 embedFingerprint 同款形态）
func polishHash(text string) string {
	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:16])
}
