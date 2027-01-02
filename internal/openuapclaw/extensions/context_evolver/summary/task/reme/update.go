package reme

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	cecontext "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/context"
	op "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/op"
	cepersistence "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/persistence"
	ceschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// TrajectoryPreprocessOp 轨迹预处理操作，按分数将轨迹分为成功/失败组。
// 对齐 Python TrajectoryPreprocessOp.async_execute。
type TrajectoryPreprocessOp struct {
	op.OpBase
}

// SuccessExtractionOp 成功轨迹经验提取操作。
// 对齐 Python SuccessExtractionOp.async_execute。
type SuccessExtractionOp struct {
	op.OpBase
	// useExtraction 是否执行提取
	useExtraction bool
	// prompts 提示词集合
	prompts *ReMeSummaryPrompts
}

// FailureExtractionOp 失败轨迹经验提取操作。
// 对齐 Python FailureExtractionOp.async_execute。
type FailureExtractionOp struct {
	op.OpBase
	// useExtraction 是否执行提取
	useExtraction bool
	// prompts 提示词集合
	prompts *ReMeSummaryPrompts
}

// ComparativeExtractionOp 对比经验提取操作（高低分对比）。
// 对齐 Python ComparativeExtractionOp.async_execute。
type ComparativeExtractionOp struct {
	op.OpBase
	// useExtraction 是否执行提取
	useExtraction bool
	// prompts 提示词集合
	prompts *ReMeSummaryPrompts
}

// ComparativeAllExtractionOp 全量对比经验提取操作。
// 对齐 Python ComparativeAllExtractionOp.async_execute。
type ComparativeAllExtractionOp struct {
	op.OpBase
	// useExtraction 是否执行提取
	useExtraction bool
	// prompts 提示词集合
	prompts *ReMeSummaryPrompts
}

// MemoryValidationOp 记忆校验操作，过滤低质量记忆。
// 对齐 Python MemoryValidationOp.async_execute。
type MemoryValidationOp struct {
	op.OpBase
	// useValidation 是否执行校验
	useValidation bool
	// prompts 提示词集合
	prompts *ReMeSummaryPrompts
}

// MemoryDeduplicationOp 记忆去重操作，基于 embedding 相似度。
// 对齐 Python MemoryDeduplicationOp.async_execute。
type MemoryDeduplicationOp struct {
	op.OpBase
	// useDeduplication 是否执行去重
	useDeduplication bool
	// similarityThreshold 相似度阈值
	similarityThreshold float64
}

// UpdateVectorStoreOp 向量存储更新操作，将记忆写入向量库。
// 对齐 Python UpdateVectorStoreOp.async_execute。
type UpdateVectorStoreOp struct {
	op.OpBase
}

// PersistMemoryOp 记忆持久化操作，将向量节点保存到外部存储。
// 对齐 Python PersistMemoryOp.async_execute。
type PersistMemoryOp struct {
	op.OpBase
	// helper 持久化助手
	helper *cepersistence.MemoryPersistenceHelper
}

// ──────────────────────────── 常量 ────────────────────────────

// remeAlgoName ReMe 持久化算法名。
// 对齐 Python PersistMemoryOp._ALGO_NAME = "reme"。
const remeAlgoName = "reme"

// ──────────────────────────── 导出函数 ────────────────────────────

// NewTrajectoryPreprocessOp 创建轨迹预处理操作。
func NewTrajectoryPreprocessOp(sc *cecontext.ServiceContext) *TrajectoryPreprocessOp {
	return &TrajectoryPreprocessOp{OpBase: *op.NewNamedOpBase(sc, "TrajectoryPreprocessOp", nil)}
}

// NewSuccessExtractionOp 创建成功轨迹经验提取操作。
func NewSuccessExtractionOp(sc *cecontext.ServiceContext, useExtraction bool) *SuccessExtractionOp {
	return &SuccessExtractionOp{
		OpBase:        *op.NewNamedOpBase(sc, "SuccessExtractionOp", map[string]any{"use_extraction": useExtraction}),
		useExtraction: useExtraction,
		prompts:       ReMeSummaryDefaultPrompts,
	}
}

// NewFailureExtractionOp 创建失败轨迹经验提取操作。
func NewFailureExtractionOp(sc *cecontext.ServiceContext, useExtraction bool) *FailureExtractionOp {
	return &FailureExtractionOp{
		OpBase:        *op.NewNamedOpBase(sc, "FailureExtractionOp", map[string]any{"use_extraction": useExtraction}),
		useExtraction: useExtraction,
		prompts:       ReMeSummaryDefaultPrompts,
	}
}

// NewComparativeExtractionOp 创建对比经验提取操作。
func NewComparativeExtractionOp(sc *cecontext.ServiceContext, useExtraction bool) *ComparativeExtractionOp {
	return &ComparativeExtractionOp{
		OpBase:        *op.NewNamedOpBase(sc, "ComparativeExtractionOp", map[string]any{"use_extraction": useExtraction}),
		useExtraction: useExtraction,
		prompts:       ReMeSummaryDefaultPrompts,
	}
}

// NewComparativeAllExtractionOp 创建全量对比经验提取操作。
func NewComparativeAllExtractionOp(sc *cecontext.ServiceContext, useExtraction bool) *ComparativeAllExtractionOp {
	return &ComparativeAllExtractionOp{
		OpBase:        *op.NewNamedOpBase(sc, "ComparativeAllExtractionOp", map[string]any{"use_extraction": useExtraction}),
		useExtraction: useExtraction,
		prompts:       ReMeSummaryDefaultPrompts,
	}
}

// NewMemoryValidationOp 创建记忆校验操作。
func NewMemoryValidationOp(sc *cecontext.ServiceContext, useValidation bool) *MemoryValidationOp {
	return &MemoryValidationOp{
		OpBase:        *op.NewNamedOpBase(sc, "MemoryValidationOp", map[string]any{"use_validation": useValidation}),
		useValidation: useValidation,
		prompts:       ReMeSummaryDefaultPrompts,
	}
}

// NewMemoryDeduplicationOp 创建记忆去重操作。
func NewMemoryDeduplicationOp(sc *cecontext.ServiceContext, useDeduplication bool, similarityThreshold float64) *MemoryDeduplicationOp {
	return &MemoryDeduplicationOp{
		OpBase: *op.NewNamedOpBase(sc, "MemoryDeduplicationOp", map[string]any{
			"use_deduplication":    useDeduplication,
			"similarity_threshold": similarityThreshold,
		}),
		useDeduplication:    useDeduplication,
		similarityThreshold: similarityThreshold,
	}
}

// NewUpdateVectorStoreOp 创建向量存储更新操作。
func NewUpdateVectorStoreOp(sc *cecontext.ServiceContext) *UpdateVectorStoreOp {
	return &UpdateVectorStoreOp{OpBase: *op.NewNamedOpBase(sc, "UpdateVectorStoreOp", nil)}
}

// NewPersistMemoryOp 创建记忆持久化操作。
func NewPersistMemoryOp(sc *cecontext.ServiceContext, helper *cepersistence.MemoryPersistenceHelper) *PersistMemoryOp {
	params := map[string]any{
		"persist_type":      "auto",
		"persist_path":      "./memories/{algo_name}/{user_id}.json",
		"milvus_host":       "localhost",
		"milvus_port":       19530,
		"milvus_collection": "vector_nodes",
	}
	if helper != nil {
		params = map[string]any{
			"persist_type":      helper.PersistType(),
			"persist_path":      helper.PersistPath(),
			"milvus_host":       helper.MilvusHost(),
			"milvus_port":       helper.MilvusPort(),
			"milvus_collection": helper.MilvusCollection(),
		}
	}
	return &PersistMemoryOp{
		OpBase: *op.NewNamedOpBase(sc, "PersistMemoryOp", params),
		helper: helper,
	}
}

// Execute 执行轨迹预处理，按分数分组。
// 对齐 Python TrajectoryPreprocessOp.async_execute。
func (op *TrajectoryPreprocessOp) Execute(ctx context.Context, rc *cecontext.RuntimeContext) (err error) {
	defer op.Trace(&err)()
	trajectories, _ := cecontext.GetTyped[[]string](rc, "trajectories")
	score, _ := cecontext.GetTyped[[]float64](rc, "score")
	// Python: threshold = context.get("threshold", 1) —— 只在键缺失时取默认值，
	// 显式传 0 保留（score >= 0 全判成功）。
	threshold := 1.0
	if v, ok := cecontext.GetTyped[float64](rc, "threshold"); ok {
		threshold = v
	}

	if len(trajectories) == 0 {
		logger.Warn(logComponent).Msg("No trajectories to preprocess")
		rc.Set("success_trajectories", []string{})
		rc.Set("failure_trajectories", []string{})
		rc.Set("all_trajectories", []string{})
		return nil
	}

	// 对齐 Python: for trajectory, score in zip(trajectories, scores) ——
	// 长度不一致时超出部分（未配对评分的轨迹）既不入 success 也不入 failure。
	var success, failure []string
	pairLen := len(trajectories)
	if len(score) < pairLen {
		pairLen = len(score)
	}
	for i := 0; i < pairLen; i++ {
		if score[i] >= threshold {
			success = append(success, trajectories[i])
		} else {
			failure = append(failure, trajectories[i])
		}
	}

	all := make([]string, len(trajectories))
	copy(all, trajectories)

	rc.Set("success_trajectories", success)
	rc.Set("failure_trajectories", failure)
	rc.Set("all_trajectories", all)

	logger.Info(logComponent).
		Int("total", len(trajectories)).
		Int("success", len(success)).
		Int("failure", len(failure)).
		Msg("Preprocessed trajectories")

	return nil
}

// Execute 执行成功轨迹经验提取。
// 对齐 Python SuccessExtractionOp.async_execute。
func (op *SuccessExtractionOp) Execute(ctx context.Context, rc *cecontext.RuntimeContext) (err error) {
	defer op.Trace(&err)()
	if !op.useExtraction {
		rc.Set("success_memories", []*ceschema.ReMeMemory{})
		return nil
	}

	successTrajectories, _ := cecontext.GetTyped[[]string](rc, "success_trajectories")
	if len(successTrajectories) == 0 {
		logger.Info(logComponent).Msg("No success trajectories to extract from")
		rc.Set("success_memories", []*ceschema.ReMeMemory{})
		return nil
	}

	llm := op.LLM()
	if llm == nil {
		return fmt.Errorf("LLM not configured in ServiceContext")
	}

	userID, _ := cecontext.GetTyped[string](rc, "user_id")
	if userID == "" {
		userID = "default"
	}
	query, _ := cecontext.GetTyped[string](rc, "query")

	var memories []*ceschema.ReMeMemory
	for _, trajectory := range successTrajectories {
		// 使用 text/template 渲染提示词，对齐 Python prompt.format()
		var buf bytes.Buffer
		if err := op.prompts.SuccessMemoryPrompt.Execute(&buf, map[string]any{
			"Query":        query,
			"StepSequence": trajectory,
			"Outcome":      "successful",
		}); err != nil {
			logger.Error(logComponent).Err(err).Msg("Failed to execute success extraction prompt template")
			return fmt.Errorf("render success extraction prompt failed: %w", err)
		}
		userPrompt := buf.String()
		response, err := llm.Generate(ctx, userPrompt)
		if err != nil {
			// 对齐 Python: 无 try/except，LLM 失败直接抛出终止本 Op
			logger.Error(logComponent).Err(err).Msg("Failed to generate success memory")
			return fmt.Errorf("generate success memory failed: %w", err)
		}

		expList := ParseJSONExperienceResponse(response)
		for _, expData := range expList {
			memory := &ceschema.ReMeMemory{
				BaseMemory: ceschema.BaseMemory{WorkspaceID: userID},
				WhenToUse:  getStringFromMap(expData, "when_to_use", ""),
				Content:    getStringFromMap(expData, "experience", ""),
				Score:      1.0,
				CreatedAt:  time.Now().UTC(),
				UpdatedAt:  time.Now().UTC(),
				Metadata: ceschema.ReMeMemoryMetadata{
					Tags:       getStringSliceFromMap(expData, "tags"),
					StepType:   ptrString(getStringFromMap(expData, "step_type", "")),
					ToolsUsed:  getStringSliceFromMap(expData, "tools_used"),
					Confidence: ptrFloat(getFloatFromMap(expData, "confidence", 1.0)),
					Freq:       0,
					Utility:    ptrFloat(0),
				},
			}
			if memory.WhenToUse == "" || memory.Content == "" {
				logger.Warn(logComponent).Msg("Failed to create ReMeMemory from parsed data")
				continue
			}
			memories = append(memories, memory)
		}
	}

	rc.Set("success_memories", memories)
	logger.Info(logComponent).
		Int("count", len(memories)).
		Msg("Extracted insights from success trajectories")

	return nil
}

// Execute 执行失败轨迹经验提取。
// 对齐 Python FailureExtractionOp.async_execute。
func (op *FailureExtractionOp) Execute(ctx context.Context, rc *cecontext.RuntimeContext) (err error) {
	defer op.Trace(&err)()
	if !op.useExtraction {
		rc.Set("failure_memories", []*ceschema.ReMeMemory{})
		return nil
	}

	failureTrajectories, _ := cecontext.GetTyped[[]string](rc, "failure_trajectories")
	if len(failureTrajectories) == 0 {
		logger.Info(logComponent).Msg("No failure trajectories to extract from")
		rc.Set("failure_memories", []*ceschema.ReMeMemory{})
		return nil
	}

	llm := op.LLM()
	if llm == nil {
		return fmt.Errorf("LLM not configured in ServiceContext")
	}

	userID, _ := cecontext.GetTyped[string](rc, "user_id")
	if userID == "" {
		userID = "default"
	}
	query, _ := cecontext.GetTyped[string](rc, "query")

	var memories []*ceschema.ReMeMemory
	for _, trajectory := range failureTrajectories {
		// 使用 text/template 渲染提示词，对齐 Python prompt.format()
		var buf bytes.Buffer
		if err := op.prompts.FailureMemoryPrompt.Execute(&buf, map[string]any{
			"Query":        query,
			"StepSequence": trajectory,
			"Outcome":      "failed",
		}); err != nil {
			logger.Error(logComponent).Err(err).Msg("Failed to execute failure extraction prompt template")
			return fmt.Errorf("render failure extraction prompt failed: %w", err)
		}
		userPrompt := buf.String()
		response, err := llm.Generate(ctx, userPrompt)
		if err != nil {
			// 对齐 Python: 无 try/except，LLM 失败直接抛出终止本 Op
			logger.Error(logComponent).Err(err).Msg("Failed to generate failure memory")
			return fmt.Errorf("generate failure memory failed: %w", err)
		}

		expList := ParseJSONExperienceResponse(response)
		for _, expData := range expList {
			memory := &ceschema.ReMeMemory{
				BaseMemory: ceschema.BaseMemory{WorkspaceID: userID},
				WhenToUse:  getStringFromMap(expData, "when_to_use", ""),
				Content:    getStringFromMap(expData, "experience", ""),
				Score:      1.0,
				CreatedAt:  time.Now().UTC(),
				UpdatedAt:  time.Now().UTC(),
				Metadata: ceschema.ReMeMemoryMetadata{
					Tags:       getStringSliceFromMap(expData, "tags"),
					StepType:   ptrString(getStringFromMap(expData, "step_type", "")),
					ToolsUsed:  getStringSliceFromMap(expData, "tools_used"),
					Confidence: ptrFloat(getFloatFromMap(expData, "confidence", 1.0)),
					Freq:       0,
					Utility:    ptrFloat(0),
				},
			}
			if memory.WhenToUse == "" || memory.Content == "" {
				logger.Warn(logComponent).Msg("Failed to create ReMeMemory from parsed data")
				continue
			}
			memories = append(memories, memory)
		}
	}

	rc.Set("failure_memories", memories)
	logger.Info(logComponent).
		Int("count", len(memories)).
		Msg("Extracted insights from failure trajectories")

	return nil
}

// Execute 执行对比经验提取（高低分轨迹对比）。
// 对齐 Python ComparativeExtractionOp.async_execute。
func (op *ComparativeExtractionOp) Execute(ctx context.Context, rc *cecontext.RuntimeContext) (err error) {
	defer op.Trace(&err)()
	if !op.useExtraction {
		rc.Set("comparative_memories", []*ceschema.ReMeMemory{})
		return nil
	}

	allTrajectories, _ := cecontext.GetTyped[[]string](rc, "all_trajectories")
	if len(allTrajectories) < 2 {
		logger.Info(logComponent).Msg("Not enough trajectories for comparative extraction")
		rc.Set("comparative_memories", []*ceschema.ReMeMemory{})
		return nil
	}

	score, _ := cecontext.GetTyped[[]float64](rc, "score")
	if len(score) == 0 {
		logger.Info(logComponent).Msg("No scores for comparative extraction")
		rc.Set("comparative_memories", []*ceschema.ReMeMemory{})
		return nil
	}

	maxScore := score[0]
	minScore := score[0]
	maxIdx := 0
	minIdx := 0
	for i, s := range score {
		if s > maxScore {
			maxScore = s
			maxIdx = i
		}
		if s < minScore {
			minScore = s
			minIdx = i
		}
	}

	if maxScore == minScore {
		logger.Info(logComponent).Msg("All scores are equal, cannot compare")
		rc.Set("comparative_memories", []*ceschema.ReMeMemory{})
		return nil
	}

	llm := op.LLM()
	if llm == nil {
		return fmt.Errorf("LLM not configured in ServiceContext")
	}

	userID, _ := cecontext.GetTyped[string](rc, "user_id")
	if userID == "" {
		userID = "default"
	}

	higherSteps := ""
	lowerSteps := ""
	if maxIdx < len(allTrajectories) {
		higherSteps = allTrajectories[maxIdx]
	}
	if minIdx < len(allTrajectories) {
		lowerSteps = allTrajectories[minIdx]
	}

	// 使用 text/template 渲染提示词，对齐 Python prompt.format()
	var buf bytes.Buffer
	if err := op.prompts.ComparativeMemoryPrompt.Execute(&buf, map[string]any{
		"HigherScore": maxScore,
		"HigherSteps": higherSteps,
		"LowerScore":  minScore,
		"LowerSteps":  lowerSteps,
	}); err != nil {
		logger.Error(logComponent).Err(err).Msg("Failed to execute comparative extraction prompt template")
		return err
	}
	userPrompt := buf.String()
	response, err := llm.Generate(ctx, userPrompt)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("Failed to generate comparative memory")
		return err
	}

	expList := ParseJSONExperienceResponse(response)
	var memories []*ceschema.ReMeMemory
	for _, expData := range expList {
		memory := &ceschema.ReMeMemory{
			BaseMemory: ceschema.BaseMemory{WorkspaceID: userID},
			WhenToUse:  getStringFromMap(expData, "when_to_use", ""),
			Content:    getStringFromMap(expData, "experience", ""),
			Score:      1.0,
			CreatedAt:  time.Now().UTC(),
			UpdatedAt:  time.Now().UTC(),
			Metadata: ceschema.ReMeMemoryMetadata{
				Tags:       getStringSliceFromMap(expData, "tags"),
				StepType:   ptrString(getStringFromMap(expData, "step_type", "")),
				ToolsUsed:  getStringSliceFromMap(expData, "tools_used"),
				Confidence: ptrFloat(getFloatFromMap(expData, "confidence", 1.0)),
				Freq:       0,
				Utility:    ptrFloat(0),
			},
		}
		if memory.WhenToUse == "" || memory.Content == "" {
			logger.Warn(logComponent).Msg("Failed to create ReMeMemory from parsed data")
			continue
		}
		memories = append(memories, memory)
	}

	rc.Set("comparative_memories", memories)
	return nil
}

// Execute 执行全量对比经验提取。
// 对齐 Python ComparativeAllExtractionOp.async_execute。
func (op *ComparativeAllExtractionOp) Execute(ctx context.Context, rc *cecontext.RuntimeContext) (err error) {
	defer op.Trace(&err)()
	if !op.useExtraction {
		rc.Set("comparative_memories", []*ceschema.ReMeMemory{})
		return nil
	}

	allTrajectories, _ := cecontext.GetTyped[[]string](rc, "all_trajectories")
	if len(allTrajectories) < 2 {
		logger.Info(logComponent).Msg("Not enough trajectories for comparative all extraction")
		rc.Set("comparative_memories", []*ceschema.ReMeMemory{})
		return nil
	}

	llm := op.LLM()
	if llm == nil {
		return fmt.Errorf("LLM not configured in ServiceContext")
	}

	userID, _ := cecontext.GetTyped[string](rc, "user_id")
	if userID == "" {
		userID = "default"
	}

	// 对齐 Python: "\n\n".join(f"# Trajectory {i+1}\n{t}" for i,t in enumerate(all_trajectories))
	var parts []string
	for i, t := range allTrajectories {
		parts = append(parts, fmt.Sprintf("# Trajectory %d\n%s", i+1, t))
	}
	trajectoriesStr := strings.Join(parts, "\n\n")

	// 使用 text/template 渲染提示词，对齐 Python prompt.format()
	var buf bytes.Buffer
	if err := op.prompts.ComparativeAllMemoryPrompt.Execute(&buf, map[string]any{
		"Trajectory": trajectoriesStr,
	}); err != nil {
		logger.Error(logComponent).Err(err).Msg("Failed to execute comparative all prompt template")
		return err
	}
	userPrompt := buf.String()
	response, err := llm.Generate(ctx, userPrompt)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("Failed to generate comparative all memory")
		return err
	}

	expList := ParseJSONExperienceResponse(response)
	var memories []*ceschema.ReMeMemory
	for _, expData := range expList {
		memory := &ceschema.ReMeMemory{
			BaseMemory: ceschema.BaseMemory{WorkspaceID: userID},
			WhenToUse:  getStringFromMap(expData, "when_to_use", ""),
			Content:    getStringFromMap(expData, "experience", ""),
			Score:      1.0,
			CreatedAt:  time.Now().UTC(),
			UpdatedAt:  time.Now().UTC(),
			Metadata: ceschema.ReMeMemoryMetadata{
				Tags:       getStringSliceFromMap(expData, "tags"),
				StepType:   ptrString(getStringFromMap(expData, "step_type", "")),
				ToolsUsed:  getStringSliceFromMap(expData, "tools_used"),
				Confidence: ptrFloat(getFloatFromMap(expData, "confidence", 1.0)),
				Freq:       0,
				Utility:    ptrFloat(0),
			},
		}
		if memory.WhenToUse == "" || memory.Content == "" {
			logger.Warn(logComponent).Msg("Failed to create ReMeMemory from parsed data")
			continue
		}
		memories = append(memories, memory)
	}

	rc.Set("comparative_memories", memories)
	return nil
}

// Execute 执行记忆校验，过滤低质量记忆。
// 对齐 Python MemoryValidationOp.async_execute。
func (op *MemoryValidationOp) Execute(ctx context.Context, rc *cecontext.RuntimeContext) (err error) {
	defer op.Trace(&err)()
	successMemories, _ := cecontext.GetTyped[[]*ceschema.ReMeMemory](rc, "success_memories")
	failureMemories, _ := cecontext.GetTyped[[]*ceschema.ReMeMemory](rc, "failure_memories")
	comparativeMemories, _ := cecontext.GetTyped[[]*ceschema.ReMeMemory](rc, "comparative_memories")

	var allMemories []*ceschema.ReMeMemory
	allMemories = append(allMemories, successMemories...)
	allMemories = append(allMemories, failureMemories...)
	allMemories = append(allMemories, comparativeMemories...)

	if len(allMemories) == 0 {
		logger.Info(logComponent).Msg("No memories to validate")
		rc.Set("validated_memories", []*ceschema.ReMeMemory{})
		return nil
	}

	if !op.useValidation {
		rc.Set("validated_memories", allMemories)
		return nil
	}

	llm := op.LLM()
	if llm == nil {
		return fmt.Errorf("LLM not configured in ServiceContext")
	}

	var validated []*ceschema.ReMeMemory
	logger.Info(logComponent).Msg(fmt.Sprintf("Validating %d memories", len(allMemories)))
	for _, memory := range allMemories {
		valid, score, reason := op.validateMemory(ctx, llm, memory)
		if valid {
			memory.Score = score
			validated = append(validated, memory)
		} else {
			logger.Warn(logComponent).
				Str("reason", reason).
				Msg("Memory validation failed")
		}
	}

	rc.Set("validated_memories", validated)
	logger.Info(logComponent).Msg(fmt.Sprintf("Validated %d out of %d memories", len(validated), len(allMemories)))
	return nil
}

// Execute 执行记忆去重，基于 embedding 相似度。
// 对齐 Python MemoryDeduplicationOp.async_execute。
func (op *MemoryDeduplicationOp) Execute(ctx context.Context, rc *cecontext.RuntimeContext) (err error) {
	defer op.Trace(&err)()
	memories, _ := cecontext.GetTyped[[]*ceschema.ReMeMemory](rc, "validated_memories")
	userID, _ := cecontext.GetTyped[string](rc, "user_id")
	if userID == "" {
		userID = "default"
	}

	if len(memories) == 0 {
		logger.Info(logComponent).Msg("No memories to deduplicate")
		rc.Set("deduplicated_memories", []*ceschema.ReMeMemory{})
		rc.Set("duplicate_count", 0)
		return nil
	}

	if !op.useDeduplication {
		rc.Set("deduplicated_memories", memories)
		rc.Set("duplicate_count", 0)
		return nil
	}

	// 对齐 Python: 缺 embedding_model 时逐条 _get_memory_embedding 返回 None
	// → warn + continue，全部丢弃但不中断 Summary 链
	embeddingModel := op.EmbeddingModel()
	if embeddingModel == nil {
		for _, memory := range memories {
			logger.Warn(logComponent).
				Str("when_to_use", memory.WhenToUse).
				Msg("No embedding model available; skipping memory during deduplication")
		}
		rc.Set("deduplicated_memories", []*ceschema.ReMeMemory{})
		rc.Set("duplicate_count", 0)
		return nil
	}
	vectorStore := op.VectorStore()

	// 对齐 Python: async_search(dummy_embedding=[0.0]*2560, top_k=1000, filter)
	logger.Info(logComponent).Msg(fmt.Sprintf("Starting deduplication for %d memories", len(memories)))

	// 获取已有记忆的 embeddings（历史上 Python 用 dummy 向量检索绕开无列出接口，
	// 这里严格对齐其 mask：全零 2560 维 + top_k=1000 + metadata_filter）
	var existingEmbeddings [][]float64
	if vectorStore != nil {
		dummyEmbedding := make([]float64, 2560)
		existingNodes, existingErr := vectorStore.Search(ctx, dummyEmbedding, 1000, map[string]any{
			"workspace_id": userID,
			"type":         "exp_memory",
		})
		if existingErr != nil {
			logger.Warn(logComponent).Err(existingErr).Msg("Failed to retrieve existing memory embeddings")
		} else {
			for _, node := range existingNodes {
				if node.Embedding != nil {
					existingEmbeddings = append(existingEmbeddings, node.Embedding)
				}
			}
		}
	}

	// 批量生成待去重记忆的 embedding（对齐 Python: async_embed_batch）。
	contents := make([]string, len(memories))
	for i, memory := range memories {
		contents[i] = memory.WhenToUse + " " + memory.Content
	}
	batchEmbeddings, batchErr := embeddingModel.EmbedBatch(ctx, contents)
	if batchErr != nil {
		logger.Warn(logComponent).Err(batchErr).Msg("Failed to generate embeddings for deduplication")
	}

	var uniqueMemories []*ceschema.ReMeMemory
	var newEmbeddings [][]float64
	duplicateCount := 0

	for i, memory := range memories {
		// 对齐 Python: if current_embedding is None → warn + continue（丢弃该条，
		// 不加入 unique_memories）。保留会绕过相似度比较，盲写重复记忆。
		var emb []float64
		if i < len(batchEmbeddings) {
			emb = batchEmbeddings[i]
		}
		if emb == nil {
			logger.Warn(logComponent).Str("when_to_use", memory.WhenToUse).Msg("Failed to generate embedding for memory, skipping")
			continue
		}

		// 与已有 embedding 比较
		isDuplicate := false
		for _, existing := range existingEmbeddings {
			if CalculateCosineSimilarity(emb, existing) > op.similarityThreshold {
				isDuplicate = true
				break
			}
		}

		// 与当前批次 unique_memories 比较
		if !isDuplicate {
			for _, newEmb := range newEmbeddings {
				if CalculateCosineSimilarity(emb, newEmb) > op.similarityThreshold {
					isDuplicate = true
					break
				}
			}
		}

		if isDuplicate {
			duplicateCount++
		} else {
			uniqueMemories = append(uniqueMemories, memory)
			newEmbeddings = append(newEmbeddings, emb)
		}
	}

	rc.Set("deduplicated_memories", uniqueMemories)
	rc.Set("duplicate_count", duplicateCount)
	logger.Info(logComponent).Msg(fmt.Sprintf("Deduplicated %d memories to %d (removed %d duplicates)", len(memories), len(uniqueMemories), duplicateCount))
	return nil
}

// Execute 执行向量存储更新，将记忆写入向量库。
// 对齐 Python UpdateVectorStoreOp.async_execute。
func (op *UpdateVectorStoreOp) Execute(ctx context.Context, rc *cecontext.RuntimeContext) (err error) {
	defer op.Trace(&err)()
	memories, _ := cecontext.GetTyped[[]*ceschema.ReMeMemory](rc, "deduplicated_memories")
	userID, _ := cecontext.GetTyped[string](rc, "user_id")
	if userID == "" {
		userID = "default"
	}

	if len(memories) == 0 {
		logger.Info(logComponent).Msg("No memories to store in vector store")
		rc.Set("stored_count", 0)
		rc.Set("memory_ids", []string{})
		return nil
	}

	embeddingModel := op.EmbeddingModel()
	if embeddingModel == nil {
		return fmt.Errorf("EmbeddingModel not configured in ServiceContext")
	}

	vectorStore := op.VectorStore()
	if vectorStore == nil {
		return fmt.Errorf("VectorStore not configured in ServiceContext")
	}

	// 批量生成 embedding
	contents := make([]string, len(memories))
	for i, memory := range memories {
		memory.WorkspaceID = userID
		contents[i] = memory.WhenToUse
	}
	logger.Info(logComponent).Msg(fmt.Sprintf("Storing %d ReMe memories to vector store...", len(memories)))

	embeddings, err := embeddingModel.EmbedBatch(ctx, contents)
	if err != nil {
		return fmt.Errorf("failed to generate embeddings: %w", err)
	}

	// 设置 embedding 并逐条 upsert
	memoryIDs := make([]string, 0, len(memories))
	storedCount := 0
	for i, memory := range memories {
		node := memory.ToVectorNode()
		if i < len(embeddings) {
			node.Embedding = embeddings[i]
		}
		if err := vectorStore.Upsert(ctx, node); err != nil {
			logger.Warn(logComponent).Err(err).Str("node_id", node.ID).Msg("Failed to upsert vector node")
			continue
		}
		logger.Debug(logComponent).Str("node_id", node.ID).Msg(fmt.Sprintf("Stored ReMe memory: %s", node.ID))
		memoryIDs = append(memoryIDs, node.ID)
		storedCount++
	}

	rc.Set("stored_count", storedCount)
	rc.Set("memory_ids", memoryIDs)
	rc.Set("memories", memories)
	logger.Info(logComponent).Msg(fmt.Sprintf("Successfully stored %d ReMe memories in vector store", storedCount))
	return nil
}

// Execute 执行记忆持久化，将向量节点保存到外部存储。
// 对齐 Python PersistMemoryOp.async_execute。
func (op *PersistMemoryOp) Execute(ctx context.Context, rc *cecontext.RuntimeContext) (err error) {
	defer op.Trace(&err)()
	userID, _ := cecontext.GetTyped[string](rc, "user_id")
	if userID == "" {
		userID = "default"
	}

	vectorStore := op.VectorStore()
	if vectorStore == nil {
		return fmt.Errorf("VectorStore not configured in ServiceContext")
	}

	allNodes := vectorStore.GetAll(map[string]any{"workspace_id": userID, "type": "exp_memory"})
	if len(allNodes) == 0 {
		logger.Info(logComponent).
			Str("user_id", userID).
			Msg("No exp_memory nodes to persist")
		rc.Set("persist_count", 0)
		return nil
	}

	// 对齐 Python: nodes_dict = {node.id: node.to_dict() for node in all_nodes}
	nodesDict := make(map[string]any, len(allNodes))
	for _, node := range allNodes {
		nodesDict[node.ID] = node.ToDict()
	}

	if op.helper != nil {
		if err := op.helper.Save(ctx, userID, remeAlgoName, nodesDict); err != nil {
			return fmt.Errorf("failed to persist memories: %w", err)
		}
	}

	rc.Set("persist_count", len(nodesDict))
	logger.Info(logComponent).
		Int("count", len(nodesDict)).
		Str("user_id", userID).
		Str("helper_type", op.persistType()).
		Msg("PersistMemoryOp (ReMe): persisted memories for user")

	return nil
}

// Helper 返回持久化助手（对齐 Python PersistMemoryOp.helper 属性）。
func (op *PersistMemoryOp) Helper() *cepersistence.MemoryPersistenceHelper {
	return op.helper
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// validateMemory 校验单条记忆质量。
// 对齐 Python MemoryValidationOp._validate_memory。
func (op *MemoryValidationOp) validateMemory(ctx context.Context, llm cecontext.LLMService, memory *ceschema.ReMeMemory) (bool, float64, string) {
	// 使用 text/template 渲染提示词，对齐 Python prompt.format()
	var buf bytes.Buffer
	if err := op.prompts.MemoryValidationPrompt.Execute(&buf, map[string]any{
		"Condition":         memory.WhenToUse,
		"TaskMemoryContent": memory.Content,
	}); err != nil {
		logger.Error(logComponent).Err(err).Msg("Failed to execute memory validation prompt template")
		return false, 0, fmt.Sprintf("LLM validation error: %v", err)
	}
	userPrompt := buf.String()
	response, err := llm.Generate(ctx, userPrompt)
	if err != nil {
		logger.Error(logComponent).Err(err).Msg("LLM validation failed for memory")
		return false, 0, fmt.Sprintf("LLM validation error: %v", err)
	}

	// 提取 ```json 代码块
	jsonBlocks := jsonBlockPattern.FindAllStringSubmatch(response, -1)
	var result map[string]any
	if len(jsonBlocks) > 0 {
		if err := json.Unmarshal([]byte(jsonBlocks[0][1]), &result); err != nil {
			logger.Error(logComponent).Err(err).Msg("Failed to parse validation JSON block")
			return false, 0, fmt.Sprintf("LLM validation error: %v", err)
		}
	} else {
		// fallback: 尝试直接解析整个响应；解析失败按 Python parsed={} 处理
		if err := json.Unmarshal([]byte(response), &result); err != nil {
			result = map[string]any{}
		}
	}
	if result == nil {
		result = map[string]any{}
	}

	isValid := true
	if rawValid, ok := result["is_valid"]; ok {
		if b, ok := rawValid.(bool); ok {
			isValid = b
		} else {
			isValid = false
		}
	}
	score := getFloatFromMap(result, "score", 0.5)
	valid := isValid && score >= 0.5
	if !valid {
		return false, score, fmt.Sprintf("Low validation score (%.2f) or marked as invalid", score)
	}
	return true, score, ""
}

// persistType 获取持久化助手的类型描述。
func (op *PersistMemoryOp) persistType() string {
	if op.helper != nil {
		return op.helper.PersistType()
	}
	return "none"
}

// ptrString 取字符串指针（用于可选字段构造）。
func ptrString(s string) *string { return &s }

// ptrFloat 取浮点数指针（用于可选字段构造）。
func ptrFloat(f float64) *float64 { return &f }

// getStringFromMap 从 map[string]any 中安全获取字符串字段。
func getStringFromMap(m map[string]any, key, defaultVal string) string {
	if v, ok := m[key]; ok && v != nil {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return defaultVal
}

// getFloatFromMap 从 map[string]any 中安全获取 float64 字段。
func getFloatFromMap(m map[string]any, key string, defaultVal float64) float64 {
	if v, ok := m[key]; ok && v != nil {
		switch n := v.(type) {
		case float64:
			return n
		case int:
			return float64(n)
		}
	}
	return defaultVal
}

// getStringSliceFromMap 从 map[string]any 中安全获取 []string 字段。
func getStringSliceFromMap(m map[string]any, key string) []string {
	if v, ok := m[key]; ok && v != nil {
		switch arr := v.(type) {
		case []string:
			return arr
		case []any:
			result := make([]string, 0, len(arr))
			for _, item := range arr {
				if s, ok := item.(string); ok {
					result = append(result, s)
				}
			}
			return result
		}
	}
	return nil
}
