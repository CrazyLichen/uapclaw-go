package adapter

import (
	"context"
	"os"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/resources_manager"
	sainterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/tools/multimodal"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/tools/web_tools"
	swarmtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	acpchat "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools/acp_chat"
	skilltools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/tools"
)

// ──────────────────────────── 常量 ────────────────────────────

// 工具名称常量，对齐 Python tool_cards 中的工具名
const (
	// ToolNamePaidSearch 付费搜索工具
	ToolNamePaidSearch = "paid_search"
	// ToolNameFreeSearch 免费搜索工具
	ToolNameFreeSearch = "free_search"
	// ToolNameWebSearch Web 搜索工具
	ToolNameWebSearch = "web_search"
	// ToolNameLocalSearch 本地搜索工具
	ToolNameLocalSearch = "local_search"
	// ToolNameCodeSearch 代码搜索工具
	ToolNameCodeSearch = "code_search"
	// ToolNameFileSearch 文件搜索工具
	ToolNameFileSearch = "file_search"
	// ToolNameReadFile 读文件工具
	ToolNameReadFile = "read_file"
	// ToolNameWriteFile 写文件工具
	ToolNameWriteFile = "write_file"
	// ToolNameListDir 列目录工具
	ToolNameListDir = "list_dir"
	// ToolNameShellExec Shell 执行工具
	ToolNameShellExec = "shell_exec"
	// ToolNameApplyPatch 应用补丁工具
	ToolNameApplyPatch = "apply_patch"
	// ToolNameAskUser 询问用户工具
	ToolNameAskUser = "ask_user"
	// ToolNameTodoRead 待办读取工具
	ToolNameTodoRead = "todo_read"
	// ToolNameTodoWrite 待办写入工具
	ToolNameTodoWrite = "todo_write"
	// ToolNameVideoUnderstanding 视频理解工具
	ToolNameVideoUnderstanding = "video_understanding"
	// ToolNameImageGeneration 图片生成工具
	ToolNameImageGeneration = "image_gen"
	// ToolNameVision 视觉工具
	ToolNameVision = "vision"
	// ToolNameAudioTranscription 音频转录工具
	ToolNameAudioTranscription = "audio_transcription"
)

// ──────────────────────────── 非导出函数 ────────────────────────────

// syncToolGroup 统一处理一组工具的热更新：启用时注册，禁用时移除。
// Python: _sync_tool_group() (interface_deep.py:1319-1350)
//
// 返回 (updated_tools, updated_registered)。
func (d *DeepAdapter) syncToolGroup(
	currentTools []tool.Tool, registered bool, enabled bool,
	createFn func() []tool.Tool, warnLabel string,
) ([]tool.Tool, bool) {
	if !enabled {
		if registered {
			d.removeRegisteredTools(currentTools)
			namesToRemove := make(map[string]bool, len(currentTools))
			for _, t := range currentTools {
				namesToRemove[t.Card().Name] = true
			}
			d.toolCards = d.pruneToolCards(d.toolCards, namesToRemove)
		}
		return nil, false
	}
	if !registered {
		newTools := d.safeCreateTools(createFn, warnLabel)
		if newTools == nil {
			return nil, false
		}
		rm := runner.GetResourceMgr()
		am := d.getAbilityManager()
		for _, t := range newTools {
			if am != nil {
				// Python: register_tool(tool, owner_id) + ability_manager.add(tool.card)
				am.AddAbility(t.Card(), t)
			} else if rm != nil {
				if err := rm.AddTool(t); err != nil {
					logger.Warn(logComponent).Err(err).Str("warn_label", warnLabel).Msg("syncToolGroup: add tool to ResourceMgr failed")
				}
			}
			d.appendToolCard([]*tool.ToolCard{t.Card()})
		}
		return newTools, len(newTools) > 0
	}
	return currentTools, registered
}

// safeCreateTools 执行 createFn 并 recover 异常（对齐 Python try/except Exception warn）。
// Python: interface_deep.py L1339-1349
func (d *DeepAdapter) safeCreateTools(createFn func() []tool.Tool, warnLabel string) (tools []tool.Tool) {
	defer func() {
		if r := recover(); r != nil {
			logger.Warn(logComponent).Any("panic", r).Str("warn_label", warnLabel).Msg("syncToolGroup reload failed")
			tools = nil
		}
	}()
	return createFn()
}

// removeRegisteredTools 移除已注册的工具。
// Python: _remove_registered_tools() (line 1351-1380)
//
// 接收工具实例列表，从实例上分别取 card.id 和 card.name，
// 传给 ResourceMgr.remove_tool(card.id) 和 AbilityManager.remove(card.name)。
func (d *DeepAdapter) removeRegisteredTools(tools []tool.Tool) {
	if len(tools) == 0 {
		return
	}

	am := d.getAbilityManager()
	rm := runner.GetResourceMgr()

	for _, t := range tools {
		card := t.Card()
		if card == nil {
			continue
		}
		if am != nil {
			// Python: unregister_tool(tool) + ability_manager.remove(tool.card.name)；
			// remove_ability 合并两步：非无状态工具同时摘除资源管理器条目
			am.RemoveAbility(card.Name)
			continue
		}
		// Python: unregister_tool 不动无状态共享工具的共享资源条目
		if rm != nil && !card.Stateless {
			if _, err := rm.RemoveTool([]string{card.ID}); err != nil {
				logger.Warn(logComponent).Err(err).Str("card_id", card.ID).Msg("failed to remove tool from ResourceMgr")
			}
		}
	}

	logger.Info(logComponent).Int("count", len(tools)).Msg("removeRegisteredTools completed")
}

// appendToolCard 追加工具卡片。
// Python: _append_tool_card() (line 1381-1410)
//
// 去重追加到 d.toolCards：若已有同名 ToolCard 则跳过。
func (d *DeepAdapter) appendToolCard(cards []*tool.ToolCard) {
	if len(cards) == 0 {
		return
	}

	// 获取当前 toolCards 列表
	current := d.toolCards

	// 去重：收集已有名称
	existing := make(map[string]bool, len(current))
	for _, c := range current {
		existing[c.Name] = true
	}

	// 追加新卡片（去重）
	for _, c := range cards {
		if !existing[c.Name] {
			current = append(current, c)
			existing[c.Name] = true
		}
	}

	d.toolCards = current
	logger.Info(logComponent).Int("total_count", len(current)).Msg("appendToolCard completed")
}

// prioritizePaidSearchToolCard 优先付费搜索工具卡片。
// Python: _prioritize_paid_search_tool_card() (line 1411-1440)
//
// 将 paid_search 工具排在 free_search 工具之前。
// 若付费搜索已注册，则将 free_search 降权排后。
func (d *DeepAdapter) prioritizePaidSearchToolCard(cards []*tool.ToolCard) []*tool.ToolCard {
	if len(cards) == 0 {
		return cards
	}

	// 检查是否有付费搜索工具
	hasPaidSearch := false
	for _, c := range cards {
		if c.Name == ToolNamePaidSearch {
			hasPaidSearch = true
			break
		}
	}

	if !hasPaidSearch {
		return cards
	}

	// 将 paid_search 排在 free_search 之前
	var paid []*tool.ToolCard
	var free []*tool.ToolCard
	var other []*tool.ToolCard

	for _, c := range cards {
		switch c.Name {
		case ToolNamePaidSearch, ToolNameWebSearch:
			paid = append(paid, c)
		case ToolNameFreeSearch, ToolNameLocalSearch, ToolNameCodeSearch, ToolNameFileSearch:
			free = append(free, c)
		default:
			other = append(other, c)
		}
	}

	result := make([]*tool.ToolCard, 0, len(cards))
	result = append(result, paid...)
	result = append(result, other...)
	result = append(result, free...)
	return result
}

// pruneToolCards 裁剪工具卡片。
// Python: _prune_tool_cards() (line 1441-1476)
//
// 按名称集合移除指定的工具卡片。
func (d *DeepAdapter) pruneToolCards(cards []*tool.ToolCard, namesToRemove map[string]bool) []*tool.ToolCard {
	if len(namesToRemove) == 0 || len(cards) == 0 {
		return cards
	}

	result := make([]*tool.ToolCard, 0, len(cards))
	for _, c := range cards {
		if !namesToRemove[c.Name] {
			result = append(result, c)
		}
	}
	return result
}

// syncMultimodalToolsForRuntime 热同步多模态工具。
// Python: _sync_multimodal_tools_for_runtime() (line 1170-1238)
// 视觉/音频/视频 注册/注销已回填，image_gen 待后续回填
func (d *DeepAdapter) syncMultimodalToolsForRuntime(ctx context.Context) {
	if d.instance == nil {
		return
	}
	reactAgent := d.instance.ReactAgent()
	if reactAgent == nil {
		return
	}

	// ── 视觉工具同步 ──
	// Python: Python: self._vision_tools, self._vision_tools_registered = self._sync_tool_group(
	//   Python: current_tools=self._vision_tools, registered=self._vision_tools_registered,
	//   Python: enabled=self._vision_model_config is not None, create_fn=..., warn_label="vision tools")
	if d.visionModelConfig != nil && !d.visionToolsRegistered {
		// Python: create_vision_tools(language, config, agent_id)——client 在
		// 工具 invoke 期自建（_call_vision_model :114），adapter 不预建
		visionTools := multimodal.CreateVisionTools(d.visionModelConfig, d.resolveRuntimeLanguage(), "")
		cards := make([]*tool.ToolCard, len(visionTools))
		for i, t := range visionTools {
			cards[i] = t.Card()
		}
		d.syncToolsToManager(ctx, cards, visionTools, nil, "vision")
		d.visionTools = visionTools // Python: self._vision_tools = tools
		d.visionToolsRegistered = true
	}
	if d.visionModelConfig == nil && d.visionToolsRegistered {
		d.removeRegisteredTools(d.visionTools) // Python: 传完整工具实例列表
		// Python: self._prune_tool_cards({t.card.name for t in current_tools})
		namesToRemove := make(map[string]bool, len(d.visionTools))
		for _, t := range d.visionTools {
			namesToRemove[t.Card().Name] = true
		}
		d.toolCards = d.pruneToolCards(d.toolCards, namesToRemove)
		d.visionTools = nil
		d.visionToolsRegistered = false
	}

	// ── 音频工具同步 ──
	// Python: _iter_runtime_audio_tools 三种情况:
	//   1. 无 api_key → 不注册任何音频工具
	//   2. 有 api_key 但 audio_model_config 为 None → 仅注册 audio_metadata
	//   3. 有完整配置 → 全部音频工具
	audioDedicated := swarmtools.DedicatedMultimodalModelConfigured(d.configBaseSnapshot(), "audio")
	if !audioDedicated {
		// 情况1: 无独立音频 key → 不注册任何音频工具
		if d.audioToolsRegistered {
			d.removeRegisteredTools(d.audioTools)
			namesToRemove := make(map[string]bool, len(d.audioTools))
			for _, t := range d.audioTools {
				namesToRemove[t.Card().Name] = true
			}
			d.toolCards = d.pruneToolCards(d.toolCards, namesToRemove)
			d.audioTools = nil
			d.audioToolsRegistered = false
		}
	} else if d.audioModelConfig == nil {
		// 情况2: 有独立 key 但无 model config → 仅注册 audio_metadata（metadata-only）
		// Python: _iter_runtime_audio_tools 在 audio_model_config=None 时
		// 调用 create_audio_tools(audio_model_config=None) 然后过滤出 audio_metadata
		if !d.audioToolsRegistered {
			// Python: create_audio_tools(audio_model_config=None) → 过滤 audio_metadata
			// 注意：Python 此模式下 audio_metadata 调用时 config=None 会报错，
			// Go 保持一致行为：创建工具但 config 不完整时调用会返回错误
			metadataTool := multimodal.NewAudioMetadataTool(nil, d.resolveRuntimeLanguage(), "")
			d.syncToolsToManager(ctx, []*tool.ToolCard{metadataTool.Card()}, []tool.Tool{metadataTool}, nil, "audio")
			d.audioTools = []tool.Tool{metadataTool}
			d.audioToolsRegistered = true
			logger.Info(logComponent).Msg("audio tools: metadata-only mode (skipping audio_transcription & audio_question_answering: incomplete audio LLM config)")
		}
	} else {
		// 情况3: 完整配置 → 全部音频工具
		if !d.audioToolsRegistered {
			audioTools := multimodal.CreateAudioTools(d.audioModelConfig, d.resolveRuntimeLanguage(), "")
			cards := make([]*tool.ToolCard, len(audioTools))
			for i, t := range audioTools {
				cards[i] = t.Card()
			}
			d.syncToolsToManager(ctx, cards, audioTools, nil, "audio")
			d.audioTools = audioTools // Python: self._audio_tools = tools
			d.audioToolsRegistered = true
		}
	}

	// ── 视频工具同步 ──
	if d.videoModelConfig != nil && !d.videoToolRegistered {
		client := d.resolveVideoModelClient()
		videoTool := multimodal.NewVideoUnderstandingTool(client, d.videoModelConfig, d.resolveRuntimeLanguage(), "")
		d.syncToolsToManager(ctx, []*tool.ToolCard{videoTool.Card()}, []tool.Tool{videoTool}, nil, "video")
		d.videoTool = videoTool // Python: self._video_tools = [video_understanding]
		d.videoToolRegistered = true
	}
	if d.videoModelConfig == nil && d.videoToolRegistered {
		d.removeRegisteredTools([]tool.Tool{d.videoTool}) // Python: 传完整工具实例列表
		d.toolCards = d.pruneToolCards(d.toolCards, map[string]bool{d.videoTool.Card().Name: true})
		d.videoTool = nil
		d.videoToolRegistered = false
	}

	// ── swarm 视频工具同步（23.8）──
	// Python: config = self._config_base（_sync_multimodal_tools_for_runtime 上下文）
	configBase := d.configBaseSnapshot()
	// Python: providers/tools.py _build_video_tools:425-440
	//   multimodal_model_enabled(config,"video") && complete_multimodal_model_configured(config,"video")
	//   → apply_video_model_config_from_yaml → env 三样齐 → [video_understanding]
	// 注：agentcore video 工具（videoModelConfig 路径）已注册同名工具时跳过，
	// 防重复注册（Python 两侧工具名相同，实际经 whitelist 去重；Go 以注册态守卫，⤴️ 对齐点）。
	swarmVideoGate := swarmtools.MultimodalModelEnabled(configBase, "video") &&
		swarmtools.CompleteMultimodalModelConfigured(configBase, "video")
	if swarmVideoGate {
		swarmtools.ApplyVideoModelConfigFromYAML(configBase)
		envComplete := os.Getenv("VIDEO_API_KEY") != "" && os.Getenv("VIDEO_API_BASE") != "" && os.Getenv("VIDEO_MODEL_NAME") != ""
		if envComplete && !d.videoToolRegistered && !d.swarmVideoToolRegistered {
			svt := swarmtools.CreateVideoUnderstandingTool()
			d.syncToolsToManager(ctx, []*tool.ToolCard{svt.Card()}, []tool.Tool{svt}, nil, "video")
			d.swarmVideoToolRegistered = true
		}
	} else if d.swarmVideoToolRegistered {
		// 热同步：门控关闭时注销（对齐 vision/audio/video 的双向同步模式）
		if d.swarmVideoTool != nil {
			d.removeRegisteredTools([]tool.Tool{d.swarmVideoTool})
			d.toolCards = d.pruneToolCards(d.toolCards, map[string]bool{d.swarmVideoTool.Card().Name: true})
			d.swarmVideoTool = nil
		}
		d.swarmVideoToolRegistered = false
	}

	// Python: providers/tools.py _build_video_gen_tools:449-456
	//   video_gen_enabled() && video_gen_configured() → [generate_video, check_video_status]
	if swarmtools.VideoGenEnabled() && swarmtools.VideoGenConfigured() {
		if !d.videoGenToolsRegistered {
			genTool := swarmtools.CreateGenerateVideoTool()
			checkTool := swarmtools.CreateCheckVideoStatusTool()
			d.syncToolsToManager(ctx,
				[]*tool.ToolCard{genTool.Card(), checkTool.Card()},
				[]tool.Tool{genTool, checkTool}, nil, "video_gen")
			d.videoGenTools = []tool.Tool{genTool, checkTool}
			d.videoGenToolsRegistered = true
		}
	} else if d.videoGenToolsRegistered {
		d.removeRegisteredTools(d.videoGenTools)
		namesToRemove := make(map[string]bool, len(d.videoGenTools))
		for _, t := range d.videoGenTools {
			namesToRemove[t.Card().Name] = true
		}
		d.toolCards = d.pruneToolCards(d.toolCards, namesToRemove)
		d.videoGenTools = nil
		d.videoGenToolsRegistered = false
	}

	// 图片生成工具同步
	// Python: interface_deep.py:1454-1460
	_, d.imageGenToolRegistered = d.syncToolGroup(
		[]tool.Tool{swarmtools.GenerateImage},
		d.imageGenToolRegistered, d.imageGenModelConfig,
		func() []tool.Tool { return []tool.Tool{swarmtools.GenerateImage} },
		"generate_image tool",
	)
}

// syncPaidSearchToolForRuntime 热同步付费搜索工具。
// Python: _sync_paid_search_tool_for_runtime() (line 1240-1270)
func (d *DeepAdapter) syncPaidSearchToolForRuntime() {
	if d.instance == nil {
		return
	}

	rm := runner.GetResourceMgr()
	if d.paidSearchRegistered {
		// 注册 paid_search 工具
		if d.paidSearchTool == nil {
			d.paidSearchTool = web_tools.NewWebPaidSearchTool(d.resolveRuntimeLanguage(), d.agentName)
		}
		if rm != nil {
			if err := rm.AddTool(d.paidSearchTool); err != nil {
				logger.Warn(logComponent).Err(err).Msg("failed to register paid search tool to ResourceMgr")
			}
		}
	} else {
		// 移除 paid_search 工具
		if d.paidSearchTool != nil {
			if rm != nil {
				if _, err := rm.RemoveTool([]string{d.paidSearchTool.Card().ID}); err != nil {
					logger.Warn(logComponent).Err(err).Msg("failed to remove paid search tool from ResourceMgr")
				}
			}
		}
	}
	logger.Info(logComponent).Bool("registered", d.paidSearchRegistered).Msg("syncPaidSearchToolForRuntime completed")
}

// refreshMultimodalConfigs 刷新多模态配置。
// Python: _refresh_multimodal_configs(config_base) (line 1304-1317)
// 注意：Python 不在此方法中设置 _video_tool_registered / _vision_tools_registered / _audio_tools_registered，
// 注册状态由 _sync_multimodal_tools_for_runtime 管理。
func (d *DeepAdapter) refreshMultimodalConfigs(configBase map[string]any) {
	d.visionModelConfig = d.buildVisionModelConfig(configBase)
	d.audioModelConfig = d.buildAudioModelConfig(configBase)
	d.videoModelConfig = d.buildVideoModelConfig(configBase)
	d.imageGenModelConfig = d.buildImageGenModelConfig(configBase)
	// Python: 不在此处设置 registered 标志，由 syncMultimodalToolsForRuntime 管理
	// Python: 将 config 同步到已有工具实例
	for _, t := range d.visionTools {
		if setter, ok := t.(interface {
			SetVisionModelConfig(*schema.VisionModelConfig)
		}); ok {
			setter.SetVisionModelConfig(d.visionModelConfig)
		}
	}
	for _, t := range d.audioTools {
		if setter, ok := t.(interface {
			SetAudioModelConfig(*schema.AudioModelConfig)
		}); ok {
			setter.SetAudioModelConfig(d.audioModelConfig)
		}
	}
}

// buildVisionModelConfig 从配置构建视觉模型配置。
// Python: _build_vision_model_config(config_base) (line 1171-1193)
//
// 链路: 先 dedicated_multimodal_model_configured 门控 → 再 apply_vision_model_config_from_yaml → 从 env 读取
func (d *DeepAdapter) buildVisionModelConfig(configBase map[string]any) *schema.VisionModelConfig {
	// 1. 先检查 models.vision 是否有独立 api_key（对齐 Python 先检查再 apply 的顺序）
	if !swarmtools.DedicatedMultimodalModelConfigured(configBase, "vision") {
		logger.Info(logComponent).Msg("skipping vision tools: no dedicated api_key in config.yaml models.vision")
		return nil
	}

	// 2. YAML 配置映射到环境变量
	swarmtools.ApplyVisionModelConfigFromYAML(configBase)

	// 3. 从环境变量构建 VisionModelConfig
	cfg := schema.VisionModelConfig{}.FromEnv()
	if cfg.APIKey == "" || cfg.BaseURL == "" || cfg.Model == "" {
		logger.Info(logComponent).Msg("vision tools skipped: incomplete config")
		return nil
	}
	return &cfg
}

// buildAudioModelConfig 从配置构建音频模型配置。
// Python: _build_audio_model_config(config_base) (line 1196-1241)
//
// 链路: 先 dedicated_multimodal_model_configured 门控 → 再 apply_audio_model_config_from_yaml → 从 env 读取
func (d *DeepAdapter) buildAudioModelConfig(configBase map[string]any) *schema.AudioModelConfig {
	// 1. 先检查 models.audio 是否有独立 api_key（对齐 Python 先检查再 apply 的顺序）
	if !swarmtools.DedicatedMultimodalModelConfigured(configBase, "audio") {
		logger.Info(logComponent).Msg("skipping audio tools: no dedicated api_key in config.yaml models.audio")
		return nil
	}

	// 2. YAML 配置映射到环境变量
	swarmtools.ApplyAudioModelConfigFromYAML(configBase)

	// 3. 从环境变量构建 AudioModelConfig
	cfg := schema.AudioModelConfig{}.FromEnv()
	if cfg.APIKey == "" || cfg.BaseURL == "" {
		logger.Info(logComponent).Msg("audio tools skipped: incomplete config")
		return nil
	}
	return &cfg
}

// buildVideoModelConfig 构建视频模型配置。
// Python: _build_video_model_config(config_base) (line 1244-1260)
//
// 注意：此处 Apply 先于 Dedicated 检查，与 vision/audio 的 Dedicated 先于 Apply 不同。
// 这是 Python 本身的设计差异（Go 忠实复刻），Apply 先执行意味着即使 Dedicated 检查失败，
// 环境变量也已被设置。vision/audio 的 Apply 在 Dedicated 检查失败时不会执行。
func (d *DeepAdapter) buildVideoModelConfig(configBase map[string]any) *schema.VideoModelConfig {
	// 1. YAML 配置映射到环境变量
	swarmtools.ApplyVideoModelConfigFromYAML(configBase)

	// 2. 检查 models.video 是否有独立 api_key
	if !swarmtools.DedicatedMultimodalModelConfigured(configBase, "video") {
		logger.Info(logComponent).Msg("skipping video_understanding: no dedicated api_key in config.yaml models.video")
		return nil
	}

	// 3. 从环境变量构建 VideoModelConfig
	cfg := schema.VideoModelConfig{}.FromEnv()
	if cfg.APIKey == "" {
		logger.Info(logComponent).Msg("video tool skipped: incomplete config (VIDEO_API_KEY not set)")
		return nil
	}
	return &cfg
}

// buildImageGenModelConfig 构建图片生成模型配置就绪标志。
// Python: _build_image_gen_model_config (interface_deep.py:1261-1269)
// 返回 bool 表示图片生成工具是否启用（Python 原实现返回 bool，通过环境变量传递配置）。
func (d *DeepAdapter) buildImageGenModelConfig(configBase map[string]any) bool {
	swarmtools.ApplyImageGenModelConfigFromYAML(configBase)

	if os.Getenv("IMAGE_GEN_API_KEY") == "" {
		logger.Info(logComponent).Msg("image gen tool skipped: incomplete config (IMAGE_GEN_API_KEY not set)")
		return false
	}
	return true
}

// getToolCards 获取工具卡片列表。
// Python: _get_tool_cards(agent_id) (interface_deep.py L2355-2512)
//
// 注意：此方法只负责非 SysOperation 工具（wiki/web_search/vision/audio/video/image_gen/xiaoyi/skill/acp_chat）。
// fs/shell/code 工具由 SysOperationRail 在 CreateDeepAgent 内部自动注册。
// Python 步骤对照：
//  1. wiki 工具 (wiki_ingest, wiki_query, wiki_lint)
//  2. 付费搜索工具 (WebPaidSearchTool)
//  3. 免费搜索工具 (WebFreeSearchTool, WebFetchWebpageTool)
//  4. 视觉工具 (create_vision_tools)
//  5. 音频工具 (_iter_runtime_audio_tools)
//  6. 视频工具 (video_understanding)
//  7. 图片生成工具 (generate_image)
//  8. 小艺手机端工具 (28个 xiaoyi_phone_tools)
//  9. SkillToolkit（SkillToolkit.get_tools 获取技能工具）
//
// 10. acp_chat (acp_agents 配置检查)
func (d *DeepAdapter) getToolCards(agentID string) []*tool.ToolCard {
	var toolCards []*tool.ToolCard

	// ── 步骤 1: wiki 工具 ──
	// Python: for wtool in [wiki_ingest, wiki_query, wiki_lint]:
	//   if not Runner.resource_mgr.get_tool(wtool.card.id): add_tool(wtool)
	//   tool_cards.append(wtool.card)
	for _, wtool := range []tool.Tool{swarmtools.WikiIngest, swarmtools.WikiQuery, swarmtools.WikiLint} {
		existing, _ := runner.GetResourceMgr().GetTool([]string{wtool.Card().ID})
		if len(existing) == 0 {
			if err := runner.GetResourceMgr().AddTool(wtool); err != nil {
				logger.Warn(logComponent).Err(err).Str("tool_name", wtool.Card().Name).Msg("failed to register wiki tool to ResourceMgr")
			}
		}
		toolCards = append(toolCards, wtool.Card())
	}

	// ── 步骤 2: 付费搜索工具 ──
	// Python:
	//   Python: if is_paid_search_enabled():
	//       Python: self._paid_search_tool = WebPaidSearchTool(language=..., agent_id=agent_id)
	//       Python: Runner.resource_mgr.add_tool(self._paid_search_tool)
	//       Python: tool_cards.append(self._paid_search_tool.card)
	//       self._paid_search_registered = True
	if web_tools.IsPaidSearchEnabled() {
		paidSearchTool := web_tools.NewWebPaidSearchTool(d.resolveRuntimeLanguage(), agentID)
		if err := runner.GetResourceMgr().AddTool(paidSearchTool); err != nil {
			logger.Warn(logComponent).Err(err).Msg("failed to register paid search tool to ResourceMgr")
		}
		toolCards = append(toolCards, paidSearchTool.Card())
		d.paidSearchTool = paidSearchTool
		d.paidSearchRegistered = true
	}

	// ── 步骤 3: 免费搜索工具 ──
	// Python:
	//   Python: for tool_cls in [WebFreeSearchTool, WebFetchWebpageTool]:
	//       Python: tool_instance = tool_cls(agent_id=agent_id)
	//       Python: Runner.resource_mgr.add_tool(tool_instance)
	//       Python: tool_cards.append(tool_instance.card)
	for _, toolCls := range []func(string, string) tool.Tool{
		web_tools.NewWebFreeSearchTool,
		web_tools.NewWebFetchWebpageTool,
	} {
		toolInst := toolCls(d.resolveRuntimeLanguage(), agentID)
		if err := runner.GetResourceMgr().AddTool(toolInst); err != nil {
			logger.Warn(logComponent).Err(err).Str("tool_name", toolInst.Card().Name).Msg("failed to register search tool to ResourceMgr")
		}
		toolCards = append(toolCards, toolInst.Card())
	}

	// ── 步骤 4: 视觉工具 ──
	// Python:
	//   Python: if self._vision_model_config is not None:
	//       Python: for tool in create_vision_tools(language=..., vision_model_config=..., agent_id=...):
	//           Python: Runner.resource_mgr.add_tool(tool)
	//           Python: tool_cards.append(tool.card)
	//           Python: self._vision_tools.append(tool)
	//       Python: self._vision_tools_registered = bool(self._vision_tools)
	if d.visionModelConfig != nil {
		visionTools := multimodal.CreateVisionTools(d.visionModelConfig, d.resolveRuntimeLanguage(), agentID)
		for _, t := range visionTools {
			if err := runner.GetResourceMgr().AddTool(t); err != nil {
				logger.Warn(logComponent).Err(err).Msg("failed to register vision tool to ResourceMgr")
			}
			toolCards = append(toolCards, t.Card())
		}
		d.visionTools = visionTools // Python: self._vision_tools = tools
		d.visionToolsRegistered = len(visionTools) > 0
	}

	// ── 步骤 5: 音频工具 ──
	// Python: _iter_runtime_audio_tools 三种情况:
	//   1. 无 api_key → 不注册任何音频工具
	//   2. 有 api_key 但 audio_model_config 为 None → 仅注册 audio_metadata
	//   3. 有完整配置 → 全部音频工具
	audioDedicated := swarmtools.DedicatedMultimodalModelConfigured(d.configBaseSnapshot(), "audio")
	if !audioDedicated {
		// 情况1: 无独立音频 key → 不注册任何音频工具
	} else if d.audioModelConfig == nil {
		// 情况2: 有独立 key 但无 model config → 仅注册 audio_metadata（metadata-only）
		metadataTool := multimodal.NewAudioMetadataTool(nil, d.resolveRuntimeLanguage(), agentID)
		if err := runner.GetResourceMgr().AddTool(metadataTool); err != nil {
			logger.Warn(logComponent).Err(err).Msg("failed to register audio_metadata tool to ResourceMgr")
		}
		toolCards = append(toolCards, metadataTool.Card())
		d.audioTools = []tool.Tool{metadataTool}
		d.audioToolsRegistered = true
		logger.Info(logComponent).Msg("getToolCards: audio tools metadata-only mode")
	} else {
		// 情况3: 完整配置 → 全部音频工具
		audioTools := multimodal.CreateAudioTools(d.audioModelConfig, d.resolveRuntimeLanguage(), agentID)
		for _, t := range audioTools {
			if err := runner.GetResourceMgr().AddTool(t); err != nil {
				logger.Warn(logComponent).Err(err).Msg("failed to register audio tool to ResourceMgr")
			}
			toolCards = append(toolCards, t.Card())
		}
		d.audioTools = audioTools // Python: self._audio_tools = tools
		d.audioToolsRegistered = len(audioTools) > 0
	}

	// ── 步骤 6: 视频工具 ──
	// Python:
	//   Python: if self._video_model_config:
	//       Python: Runner.resource_mgr.add_tool(video_understanding)
	//       Python: tool_cards.append(video_understanding.card)
	//       Python: self._video_tool_registered = True
	if d.videoModelConfig != nil {
		client := d.resolveVideoModelClient()
		videoTool := multimodal.NewVideoUnderstandingTool(client, d.videoModelConfig, d.resolveRuntimeLanguage(), agentID)
		if err := runner.GetResourceMgr().AddTool(videoTool); err != nil {
			logger.Warn(logComponent).Err(err).Msg("failed to register video_understanding to ResourceMgr")
		}
		toolCards = append(toolCards, videoTool.Card())
		d.videoTool = videoTool // Python: self._video_tools = [video_understanding]
		d.videoToolRegistered = true
	}

	// ── 步骤 7: 图片生成工具 ──
	// Python:
	//   Python: self._image_gen_tool_registered = False（if 之前前置重置，对齐 interface_deep.py L2426）
	//   Python: if self._image_gen_model_config:
	//       Python: Runner.resource_mgr.add_tool(generate_image)
	//       Python: tool_cards.append(generate_image.card)
	//       Python: self._image_gen_tool_registered = True
	//       Python: except Exception → logger.warning("generate_image tool registration failed")
	d.imageGenToolRegistered = false
	if d.imageGenModelConfig {
		if err := runner.GetResourceMgr().AddTool(swarmtools.GenerateImage); err != nil {
			logger.Warn(logComponent).Err(err).Msg("generate_image tool registration failed")
		} else {
			toolCards = append(toolCards, swarmtools.GenerateImage.Card())
			d.imageGenToolRegistered = true
		}
	}

	// Python:
	//   Python: xiaoyi_phone_tools_enabled = config_base.get("channels", {}).get("xiaoyi", {}).get("phone_tools_enabled", False)
	//   Python: if xiaoyi_phone_tools_enabled and not self._xiaoyi_phone_tools_registered:
	//    Python: _xiaoyi_tools 工具列表（get_user_location, create_note, search_notes 等）
	//       Python: for xt in _xiaoyi_tools:
	//           Python: Runner.resource_mgr.add_tool(xt)
	//           Python: tool_cards.append(xt.card)
	//       Python: self._xiaoyi_phone_tools_registered = True
	// ⤵️ 10.6.24: 小艺手机端工具类 (28个) 尚未实现
	// 待实现：从 configBase["channels"]["xiaoyi"]["phone_tools_enabled"] 读取开关，
	// 若启用且未注册则构造小艺工具列表（getUserLocation、createNote、searchNotes 等），
	// 逐个注册到 ResourceMgr 并追加卡片，最后置 d.xiaoyiPhoneToolsRegistered = true。

	// ── 步骤 9: SkillToolkit ──
	// Python:
	//   Python: skill_toolkit = SkillToolkit(manager=self._skill_manager)
	//   Python: for tool in skill_toolkit.get_tools():
	//       Python: if not Runner.resource_mgr.get_tool(tool.card.id):
	//           Python: Runner.resource_mgr.add_tool(tool)
	//       Python: tool_cards.append(tool.card)
	if d.skillManager != nil {
		skillToolkit := skilltools.NewSkillToolkit(d.skillManager)
		// 安装/卸载技能后重载技能 rail 并清会话基线
		skillToolkit.SetSkillsChangedHook(d.RefreshSkillRails)
		var skillToolNames []string
		for _, t := range skillToolkit.GetTools() {
			existing, _ := runner.GetResourceMgr().GetTool([]string{t.Card().ID})
			if len(existing) == 0 {
				_ = runner.GetResourceMgr().AddTool(t)
			}
			toolCards = append(toolCards, t.Card())
			skillToolNames = append(skillToolNames, t.Card().ID)
		}
		logger.Info(logComponent).Strs("tools", skillToolNames).Msg("getToolCards: SkillToolkit registered")
	}

	// ── 步骤 9.5: SymphonyToolkit ──
	// Python: interface_deep.py:12635-12652（SymphonyToolkit.get_tools + 注册）
	symphonyTools := d.safeCreateTools(func() []tool.Tool {
		return d.createSymphonyTools(d.configBaseSnapshot())
	}, "symphony tools")
	if len(symphonyTools) > 0 {
		symphonyNames := make([]string, 0, len(symphonyTools))
		for _, st := range symphonyTools {
			card := st.Card()
			if card == nil {
				continue
			}
			existing, _ := runner.GetResourceMgr().GetTool([]string{card.ID})
			if len(existing) == 0 {
				if err := runner.GetResourceMgr().AddTool(st); err != nil {
					logger.Warn(logComponent).Err(err).Str("tool_name", card.Name).
						Msg("getToolCards: failed to register symphony tool")
				}
			}
			toolCards = append(toolCards, card)
			symphonyNames = append(symphonyNames, card.Name)
		}
		d.symphonyTools = symphonyTools
		d.symphonyToolsRegistered = len(symphonyTools) > 0
		logger.Info(logComponent).Strs("tools", symphonyNames).
			Msg("getToolCards: SymphonyToolkit registered")
	} else {
		d.symphonyTools = nil
		d.symphonyToolsRegistered = false
	}

	// ── 步骤 10: acp_chat ──
	// Python: acp_cfg = get_config().get("acp_agents")
	// Python: if isinstance(acp_cfg, dict) and acp_cfg:
	//     Python: if not Runner.resource_mgr.get_tool(acp_chat.card.id):
	//         Python: Runner.resource_mgr.add_tool(acp_chat)
	//     Python: tool_cards.append(acp_chat.card)
	// ⤴️ 10.6.24d 回填点①：acp_agents 配置检查 + 注册 + append
	if acpCfg, ok := d.configBaseSnapshot()["acp_agents"].(map[string]any); ok && len(acpCfg) > 0 {
		acpChat := acpchat.NewAcpChatTool(d.configBaseSnapshot())
		for _, at := range acpChat.GetTools() {
			if existing, gerr := runner.GetResourceMgr().GetTool([]string{at.Card().ID}); gerr != nil || len(existing) == 0 {
				if aerr := runner.GetResourceMgr().AddTool(at); aerr != nil {
					logger.Warn(logComponent).Err(aerr).Str("tool", "acp_chat").
						Msg("Failed to register tool to ResourceMgr")
					continue
				}
			}
			toolCards = append(toolCards, at.Card())
		}
	}

	// 优先付费搜索
	toolCards = d.prioritizePaidSearchToolCard(toolCards)

	logger.Info(logComponent).
		Str("agent_id", agentID).
		Int("tool_count", len(toolCards)).
		Msg("getToolCards completed")

	return toolCards
}

// getAbilityManager 获取当前实例的 AbilityManager。
func (d *DeepAdapter) getAbilityManager() sainterfaces.AbilityManagerInterface {
	if d.instance == nil {
		return nil
	}
	reactAgent := d.instance.ReactAgent()
	if reactAgent == nil {
		return nil
	}
	return reactAgent.AbilityManager()
}

// syncToolsToManager 将工具同步到 AbilityManager 和 ResourceMgr。
// 内部辅助方法，供 syncToolGroup 和 removeRegisteredTools 使用。
// toolCards 用于 AbilityManager.Add（需要 schema.Ability），
// toolInstances 用于 ResourceMgr.AddTool（需要 tool.Tool）。
func (d *DeepAdapter) syncToolsToManager(ctx context.Context, toolCards []*tool.ToolCard, toolInstances []tool.Tool, toRemove []string, tag string) {
	_ = ctx
	am := d.getAbilityManager()
	rm := runner.GetResourceMgr()

	// 注册工具：有实例对时走 AddAbility（card + 资源统一入口，对齐 register_tool + add）；
	// 仅有卡片时保持 am.Add
	for i, t := range toolInstances {
		if t == nil {
			continue
		}
		card := t.Card()
		if card == nil && i < len(toolCards) {
			card = toolCards[i]
		}
		if card == nil {
			continue
		}
		if am != nil {
			am.AddAbility(card, t)
			continue
		}
		if rm != nil {
			if tag != "" {
				_ = rm.AddTool(t, resources_manager.WithTag(resources_manager.Tag(tag)))
			} else {
				_ = rm.AddTool(t)
			}
		}
	}
	for i := len(toolInstances); i < len(toolCards); i++ {
		if tc := toolCards[i]; tc != nil && am != nil {
			am.Add(tc)
		}
	}

	// 移除工具
	if len(toRemove) > 0 {
		if am != nil {
			am.RemoveAbility(toRemove...)
		} else if rm != nil {
			if tag != "" {
				_, _ = rm.RemoveTool(toRemove, resources_manager.WithTag(resources_manager.Tag(tag)))
			} else {
				_, _ = rm.RemoveTool(toRemove)
			}
		}
	}
}
