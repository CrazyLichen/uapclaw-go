package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/e2a"
	"github.com/uapclaw/uapclaw-go/internal/swarm/extensions"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/control/repositories"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin"
	personalcontext "github.com/uapclaw/uapclaw-go/internal/swarm/server/personal_context"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// acpChannelID ACP 通道标识
	acpChannelID = "acp"
	// errCodeNotImplemented 未实现错误码
	errCodeNotImplemented = "NOT_IMPLEMENTED"
	// errMsgNotImplemented 未实现错误消息
	errMsgNotImplemented = "方法尚未实现"
)

// ──────────────────────────── 非导出函数 ────────────────────────────

// handleMessage 处理单个 E2A 请求信封，对齐 Python AgentWebSocketServer._handle_message。
// 流程：E2AEnvelope → AgentRequest → switch 分发 → writeResponse 写入 RecvCh。
func (s *AgentServer) handleMessage(ctx context.Context, envelope *e2a.E2AEnvelope) {
	// 1. 转为 AgentRequest
	request, err := e2a.E2AToAgentRequest(envelope)
	if err != nil {
		logger.Error(logComponent).
			Err(err).
			Str("request_id", envelope.RequestID).
			Msg("E2AEnvelope to AgentRequest conversion failed")
		s.writeErrorResponse(envelope.RequestID, envelope.Channel, err.Error(), "E2A_CONVERT_ERROR")
		return
	}

	// 2. ACP channel 特殊处理：注入 client_capabilities 到 metadata（排除 INITIALIZE 方法）
	if request.ChannelID == acpChannelID && request.ReqMethod != schema.ReqMethodInitialize {
		s.injectACPCapabilities(request, envelope)
	}

	// 3. before_chat_request 钩子（对齐 Python: agent_ws_server.py _trigger_before_chat_request_hook L1042-1061）
	// 当 req_method 为 CHAT_SEND/CHAT_RESUME/CHAT_ANSWER 时触发；
	// 扩展可修改 params，FromMap 写回后重新序列化进 request.Params。
	// params 非 dict（JSON 数组/字符串等）时归一化为空 map 并强制写回（对齐 Python L1044-1046）。
	if request.ReqMethod == schema.ReqMethodChatSend ||
		request.ReqMethod == schema.ReqMethodChatResume ||
		request.ReqMethod == schema.ReqMethodChatAnswer {
		extReg, extErr := extensions.GetInstanceErr()
		if extErr == nil && extReg != nil {
			reqMethodStr := string(request.ReqMethod)
			var params map[string]any
			if len(request.Params) > 0 {
				_ = json.Unmarshal(request.Params, &params) // 延迟解析 params
			}
			if params == nil {
				// 非 dict 时清洗为空 map（对齐 Python: request.params = {}）
				params = map[string]any{}
				if raw, err := json.Marshal(params); err == nil {
					request.Params = raw
				}
			}
			hookCtx := &extensions.AgentServerChatHookContext{
				RequestID: request.RequestID,
				ChannelID: request.ChannelID,
				SessionID: request.SessionID,
				ReqMethod: &reqMethodStr,
				Params:    params,
			}
			data := hookCtx.ToMap()
			extReg.Trigger(ctx, extensions.AgentServerBeforeChatRequest, data)
			hookCtx.FromMap(data)
			if hookCtx.Params != nil {
				if raw, err := json.Marshal(hookCtx.Params); err == nil {
					request.Params = raw
				}
			}
		}
	}

	// 4. 按 request.ReqMethod switch 分发。
	// 绝大多数方法统一由具体 handler 返回 (resp, err)，最后一段再统一写回响应；
	// 少数 handler（取消、流式、非流式聊天）自己负责写回，走完即 return，
	// 因此那一组 case 不做赋值。下面每个内容分组前的注释标出该组的功能归类。

	// 3b. chat.send 入口采集隐式反馈：用户在推荐后的文本回复关联到最近推荐。
	// best-effort，失败绝不影响主 chat 流（见 tryRecordImplicitFeedback 实现）。
	// 位置对齐 Python agent_ws_server.py:3353-3355（before_chat_request hook 之后、
	// 流式分发之前）。
	// Python: if request.req_method == ReqMethod.CHAT_SEND: await self._try_record_implicit_feedback(request)
	if request.ReqMethod == schema.ReqMethodChatSend {
		s.tryRecordImplicitFeedback(request)
	}

	// RSI 优化平台：rsi.* method 统一分发（B2；对齐 Python
	// agent_ws_server.py:3181-3186 的前缀分支，handle_rsi.go 自己写响应）。
	if strings.HasPrefix(string(request.ReqMethod), "rsi.") {
		s.HandleRSIRequest(ctx, request)
		return
	}

	// 主动上下文（24.3）：personal_context.* method 统一分发（对齐 Python
	// agent_ws_server.py 挂独立 handler handle_personal_context_request 的层次；
	// ws_handler 自己构造响应写回，含流式 stream_graph/stream_tree 分帧）。
	if personalcontext.IsPersonalContextMethod(request.ReqMethod) {
		_, _ = personalcontext.HandlePersonalContextRequest(
			s.personalContext, s, request, nil)
		return
	}

	// 知识库管理面（领域三十 30.1）：kb.* method 统一分发（Python 无对应物，
	// 独立编排域；handle_kb 自己构造响应写回）。
	if kbadmin.IsKBMethod(string(request.ReqMethod)) {
		s.HandleKBRequest(ctx, request)
		return
	}

	// 会话生命周期（lifecycle 对齐批）：lifecycle method 集合独占分发，
	// 不落入后续 adapter/旧路径（Python agent_ws_server.py:2856
	// `if await self._handle_lifecycle_request(...): return` 同位语义）。
	if resp, consumed := s.HandleLifecycleRequest(request); consumed {
		s.writeResponse(request.RequestID, request.ChannelID, resp)
		return
	}

	// 诊断工作流分流（领域三十一 31.10 拍板 7：分流在 envelope 层）：
	// chat.send 且目标会话 mode 命中 agent.workflow.* → 交诊断 runner；
	// 跳过普通对话链路（BuildInputs/记忆钩子/adapter 构造/AppendHistoryRecord——
	// workflow 不是对话链路，事件由 runner 主动追加历史）；coordinator 不经。
	if isWorkflowModeChatSend(request) {
		s.HandleWorkflowChatSend(ctx, request)
		return
	}

	var resp *schema.AgentResponse
	switch request.ReqMethod {
	// 语音任务（23.9 复审批2 后半：checkpoint ACK 与产物文件查询）
	case schema.ReqMethodVoiceTaskCheckpointAck:
		resp, err = s.handleVoiceTaskCheckpointAck(ctx, request)
	case schema.ReqMethodVoiceTaskFiles:
		resp, err = s.handleVoiceTaskFiles(ctx, request)
	// Session 管理
	case schema.ReqMethodSessionList:
		resp, err = s.handleSessionList(ctx, request)
	case schema.ReqMethodSessionRename:
		resp, err = s.handleSessionRename(ctx, request)
	case schema.ReqMethodSessionSwitch:
		resp, err = s.handleSessionSwitch(ctx, request)
	case schema.ReqMethodSessionPlanStatus:
		resp, err = s.handleSessionPlanStatus(ctx, request)
	case schema.ReqMethodSymphonyGraphStatus:
		resp, err = s.handleSymphonyGraphStatus(ctx, request)
	case schema.ReqMethodSymphonyGraph:
		resp, err = s.handleSymphonyGraph(ctx, request)
	case schema.ReqMethodSessionGetMetadata:
		resp, err = s.handleSessionGetMetadata(ctx, request)
	case schema.ReqMethodSessionRewind:
		resp, err = s.handleSessionRewind(ctx, request)
	case schema.ReqMethodSessionRewindAndRestore:
		resp, err = s.handleSessionRewindAndRestore(ctx, request)
	case schema.ReqMethodSessionRewindContext:
		resp, err = s.handleSessionRewindContext(ctx, request)
	case schema.ReqMethodSessionRewindCompact:
		resp, err = s.handleSessionRewindCompact(ctx, request)
	case schema.ReqMethodHistoryListTurns:
		resp, err = s.handleHistoryListTurns(ctx, request)
	case schema.ReqMethodSessionRestoreFiles:
		resp, err = s.handleSessionRestoreFiles(ctx, request)
	case schema.ReqMethodSessionMessageContinueQueued:
		resp, err = s.handleSessionMessageContinueQueued(ctx, request)
	case schema.ReqMethodSessionRebindProject:
		resp, err = s.handleSessionRebindProject(ctx, request)
	// 模型目录（23.4d，27.4 回填闭环）
	case schema.ReqMethodModelsGet:
		resp, err = s.HandleModelsGet(ctx, request)
	case schema.ReqMethodModelsUpsert:
		resp, err = s.HandleModelsUpsert(ctx, request)
	case schema.ReqMethodModelsDelete:
		resp, err = s.HandleModelsDelete(ctx, request)
	case schema.ReqMethodModelsReferences:
		resp, err = s.HandleModelsReferences(ctx, request)
	case schema.ReqMethodModelGroupsList:
		resp, err = s.HandleModelGroupsList(ctx, request)
	case schema.ReqMethodModelGroupsUpsert:
		resp, err = s.HandleModelGroupsUpsert(ctx, request)
	case schema.ReqMethodModelGroupsDelete:
		resp, err = s.HandleModelGroupsDelete(ctx, request)
	case schema.ReqMethodVendorsList:
		resp, err = s.HandleVendorsList(ctx, request)
	case schema.ReqMethodVendorsFetchModels:
		resp, err = s.HandleVendorsFetchModels(ctx, request)
	case schema.ReqMethodSessionSelectionSet:
		resp, err = s.HandleSessionSelectionSet(ctx, request)
	// 会话素材（session_assets.py 四方法，2026-11-27 补移植）
	case schema.ReqMethodSessionAssetsList:
		resp, err = s.HandleSessionAssetsList(ctx, request)
	case schema.ReqMethodSessionAssetsRegister:
		resp, err = s.HandleSessionAssetsRegister(ctx, request)
	case schema.ReqMethodSessionAssetsRename:
		resp, err = s.HandleSessionAssetsRename(ctx, request)
	case schema.ReqMethodSessionAssetsRemove:
		resp, err = s.HandleSessionAssetsRemove(ctx, request)
	// 项目控制面（project_repository.py，Phase 1 只读：list/info/sessions 族）
	case schema.ReqMethodProjectList,
		schema.ReqMethodProjectInfo,
		schema.ReqMethodProjectPinnedSessions,
		schema.ReqMethodProjectGetSessions,
		schema.ReqMethodProjectGetCronSessions,
		schema.ReqMethodProjectCronResolveBinding:
		resp = repositories.HandleProjectRequest(request)
	// 项目控制面写方法（project_adapter.py，执行平面）
	case schema.ReqMethodProjectCreate:
		resp, err = s.handleProjectCreate(ctx, request)
	case schema.ReqMethodProjectRename:
		resp, err = s.handleProjectRename(ctx, request)
	case schema.ReqMethodProjectPin:
		resp, err = s.handleProjectPin(ctx, request)
	case schema.ReqMethodProjectRemove:
		resp, err = s.handleProjectRemove(ctx, request)
	case schema.ReqMethodProjectRestore:
		resp, err = s.handleProjectRestore(ctx, request)
	// 项目 Git 操作（project_adapter.py，27.6）
	case schema.ReqMethodProjectGitStatus:
		resp, err = s.handleProjectGitStatus(ctx, request, false)
	case schema.ReqMethodProjectGitProbe:
		resp, err = s.handleProjectGitStatus(ctx, request, true)
	case schema.ReqMethodProjectGitInit:
		resp, err = s.handleProjectGitInit(ctx, request)
	case schema.ReqMethodProjectGitSwitchBranch:
		resp, err = s.handleProjectGitSwitchBranch(ctx, request)
	case schema.ReqMethodProjectGitCreateBranch:
		resp, err = s.handleProjectGitCreateBranch(ctx, request)
	case schema.ReqMethodProjectGitCommit:
		resp, err = s.handleProjectGitCommit(ctx, request)
	case schema.ReqMethodProjectGitPush:
		resp, err = s.handleProjectGitPush(ctx, request)
	case schema.ReqMethodProjectGitDiffStatus:
		resp, err = s.handleProjectGitDiffStatus(ctx, request)
	case schema.ReqMethodProjectGitTurnDiffList:
		resp, err = s.handleProjectGitTurnDiffList(ctx, request)
	case schema.ReqMethodProjectGitTurnDiff:
		resp, err = s.handleProjectGitTurnDiff(ctx, request)
	case schema.ReqMethodProjectGitDiscardTurnChanges:
		resp, err = s.handleProjectGitDiscardTurnChanges(ctx, request)
	case schema.ReqMethodProjectGitRedoTurnChanges:
		resp, err = s.handleProjectGitRedoTurnChanges(ctx, request)
	// 会话控制面（session_repository.py pin/color_set/preview）
	case schema.ReqMethodSessionPin,
		schema.ReqMethodSessionColorSet,
		schema.ReqMethodSessionPreview:
		resp = repositories.HandleSessionRequest(request)
	// 扩展设备管理（extension_package_manager.py 分派，interface.py:2980）
	case schema.ReqMethodAgentTemplatesList,
		schema.ReqMethodAgentTemplatesShow,
		schema.ReqMethodAgentTemplatesFileList,
		schema.ReqMethodAgentTemplatesFileRead,
		schema.ReqMethodAgentTemplatesCreate,
		schema.ReqMethodAgentTemplatesImportLocal,
		schema.ReqMethodAgentTemplatesInstall,
		schema.ReqMethodAgentTemplatesUninstall,
		schema.ReqMethodAgentTemplatesUpdate,
		schema.ReqMethodAgentTemplatesDelete,
		schema.ReqMethodAgentGroupsList,
		schema.ReqMethodAgentGroupsShow,
		schema.ReqMethodAgentGroupsFileList,
		schema.ReqMethodAgentGroupsFileRead,
		schema.ReqMethodAgentGroupsCreate,
		schema.ReqMethodAgentGroupsImportLocal,
		schema.ReqMethodAgentGroupsInstall,
		schema.ReqMethodAgentGroupsUninstall,
		schema.ReqMethodPluginPackagesInstall,
		schema.ReqMethodPluginPackagesUninstall:
		resp = HandlePackageCatalogRequest(request)
	// 配置面板（27.4，Python: config_adapter.py ConfigAdapter.handle 分派）
	case schema.ReqMethodConfigGet,
		schema.ReqMethodConfigSet,
		schema.ReqMethodConfigSaveAll,
		schema.ReqMethodConfigValidateModel,
		schema.ReqMethodModelsReplaceAll,
		schema.ReqMethodConfigMoaStatus,
		schema.ReqMethodModelsList,
		schema.ReqMethodModelsValidate,
		schema.ReqMethodModelsZenEntries,
		schema.ReqMethodModelsZenWarm,
		schema.ReqMethodLocaleGetConf,
		schema.ReqMethodLocaleSetConf,
		schema.ReqMethodMemoryForbiddenGet,
		schema.ReqMethodMemoryForbiddenSet,
		schema.ReqMethodPermissionsOwnerScopesGet,
		schema.ReqMethodPermissionsOwnerScopesSet:
		resp, err = s.handleConfigPanelRequest(ctx, request)
	// 推荐面板（10.7.2）
	case schema.ReqMethodRecommendation:
		resp, err = s.handleRecommendation(ctx, request)
	case schema.ReqMethodPromptSuggestionCancel:
		resp, err = s.handlePromptSuggestionCancel(ctx, request)
	// 轨迹查询（22.7）
	case schema.ReqMethodTrajectorySubjectsList,
		schema.ReqMethodTrajectoryStreamFramesGet,
		schema.ReqMethodTrajectorySequencesGet,
		schema.ReqMethodTrajectoryCheckpointsGet,
		schema.ReqMethodTrajectoryUsageGet,
		schema.ReqMethodTrajectorySubjectGet,
		schema.ReqMethodTrajectoryRawGet,
		schema.ReqMethodTrajectoryArchiveOpen,
		schema.ReqMethodTrajectoryBlobRead,
		schema.ReqMethodTrajectoryBlobClose:
		resp, err = s.handleTrajectoryRequest(ctx, request)
	// 诊断（22.9）
	case schema.ReqMethodDiagnosisRun,
		schema.ReqMethodDiagnosisList,
		schema.ReqMethodDiagnosisGet,
		schema.ReqMethodDiagnosisCancel,
		schema.ReqMethodDiagnosisDelete,
		schema.ReqMethodDiagnosisTtseTrigger:
		resp, err = s.handleDiagnosisRequest(ctx, request)
	// 团队
	case schema.ReqMethodTeamDelete:
		resp, err = s.handleTeamDelete(ctx, request)
	case schema.ReqMethodTeamSnapshot:
		resp, err = s.handleTeamSnapshot(ctx, request)
	case schema.ReqMethodTeamHistoryGet:
		resp, err = s.handleTeamHistoryGet(ctx, request)
	case schema.ReqMethodTeamMqPublish:
		// 15.16b：外部团队事件 Gateway 中继（原 ⤴️25.6 登记已随 15.16b 提前落地核销）
		resp, err = s.handleTeamMqPublishRelay(ctx, request)
	// 历史
	case schema.ReqMethodHistoryGet:
		if request.IsStream {
			chunks, chunkErr := s.handleHistoryGetStream(ctx, request)
			if chunkErr != nil {
				err = chunkErr
			} else {
				for i, chunk := range chunks {
					s.writeChunk(request.RequestID, request.ChannelID, chunk, i+1, true)
				}
				resp = nil // 流式已通过 writeChunk 发送
			}
		} else {
			resp, err = s.handleHistoryGet(ctx, request)
		}
	// 命令
	case schema.ReqMethodCommandAddDir:
		resp, err = s.handleCommandAddDir(ctx, request)
	case schema.ReqMethodCommandChrome:
		resp, err = s.handleCommandChrome(ctx, request)
	case schema.ReqMethodCommandCompact:
		resp, err = s.handleCommandCompact(ctx, request)
	case schema.ReqMethodCommandContext:
		resp, err = s.handleCommandContext(ctx, request)
	case schema.ReqMethodCommandRecap:
		resp, err = s.handleCommandRecap(ctx, request)
	case schema.ReqMethodCommandDiff:
		resp, err = s.handleCommandDiff(ctx, request)
	case schema.ReqMethodCommandModel:
		resp, err = s.handleCommandModel(ctx, request)
	case schema.ReqMethodCommandMCP:
		resp, err = s.handleCommandMCP(ctx, request)
	case schema.ReqMethodMcpList,
		schema.ReqMethodMcpShow,
		schema.ReqMethodMcpConnect,
		schema.ReqMethodMcpCancelConnect,
		schema.ReqMethodMcpDisconnect,
		schema.ReqMethodMcpRegisterCustom,
		schema.ReqMethodMcpDeleteCustom,
		schema.ReqMethodMcpSaveCredentials:
		resp, err = s.HandleMcpRequest(ctx, request)
	case schema.ReqMethodCommandSandbox:
		resp, err = s.handleCommandSandbox(ctx, request)
	case schema.ReqMethodCommandResume:
		resp, err = s.handleCommandResume(ctx, request)
	case schema.ReqMethodCommandSession:
		resp, err = s.handleCommandSession(ctx, request)
	case schema.ReqMethodCommandStatus:
		resp, err = s.handleCommandStatus(ctx, request)
	// 浏览器
	case schema.ReqMethodBrowserStart:
		resp, err = s.handleBrowserStart(ctx, request)
	case schema.ReqMethodBrowserRuntimeRestart:
		resp, err = s.handleBrowserRuntimeRestart(ctx, request)
	// 配置/Agent 重载
	case schema.ReqMethodConfigCacheClear:
		resp, err = s.handleConfigCacheClear(ctx, request)
	case schema.ReqMethodAgentReloadConfig:
		resp, err = s.handleAgentReloadConfig(ctx, request)
	// 扩展/钩子
	case schema.ReqMethodExtensionsList:
		resp, err = s.handleExtensionsList(ctx, request)
	case schema.ReqMethodExtensionsImport:
		resp, err = s.handleExtensionsImport(ctx, request)
	case schema.ReqMethodExtensionsDelete:
		resp, err = s.handleExtensionsDelete(ctx, request)
	case schema.ReqMethodExtensionsToggle:
		resp, err = s.handleExtensionsToggle(ctx, request)
	case schema.ReqMethodHooksList:
		resp, err = s.handleHooksList(ctx, request)
	// 编排器
	case schema.ReqMethodHarnessPackagesGet:
		resp, err = s.handleHarnessPackagesGet(ctx, request)
	case schema.ReqMethodHarnessPackagesScan:
		resp, err = s.handleHarnessPackagesScan(ctx, request)
	case schema.ReqMethodHarnessPackagesActivate:
		resp, err = s.handleHarnessPackagesActivate(ctx, request)
	case schema.ReqMethodHarnessPackagesDeactivate:
		resp, err = s.handleHarnessPackagesDeactivate(ctx, request)
	case schema.ReqMethodHarnessPackagesDelete:
		resp, err = s.handleHarnessPackagesDelete(ctx, request)
	// 调度
	case schema.ReqMethodScheduleCheckConfig:
		resp, err = s.handleScheduleCheckConfig(ctx, request)
	case schema.ReqMethodScheduleUpdateConfig:
		resp, err = s.handleScheduleUpdateConfig(ctx, request)
	case schema.ReqMethodScheduleCreate:
		resp, err = s.handleScheduleCreate(ctx, request)
	case schema.ReqMethodScheduleRun:
		resp, err = s.handleScheduleRun(ctx, request)
	case schema.ReqMethodScheduleList:
		resp, err = s.handleScheduleList(ctx, request)
	case schema.ReqMethodScheduleStatus:
		resp, err = s.handleScheduleStatus(ctx, request)
	case schema.ReqMethodScheduleLogs:
		resp, err = s.handleScheduleLogs(ctx, request)
	case schema.ReqMethodScheduleCancel:
		resp, err = s.handleScheduleCancel(ctx, request)
	case schema.ReqMethodScheduleDelete:
		resp, err = s.handleScheduleDelete(ctx, request)
	// Agent管理
	case schema.ReqMethodAgentsList:
		resp, err = s.handleAgentsList(ctx, request)
	case schema.ReqMethodAgentsGet:
		resp, err = s.handleAgentsGet(ctx, request)
	case schema.ReqMethodAgentsCreate:
		resp, err = s.handleAgentsCreate(ctx, request)
	case schema.ReqMethodAgentsUpdate:
		resp, err = s.handleAgentsUpdate(ctx, request)
	case schema.ReqMethodAgentsDelete:
		resp, err = s.handleAgentsDelete(ctx, request)
	case schema.ReqMethodAgentsEnable:
		resp, err = s.handleAgentsEnable(ctx, request)
	case schema.ReqMethodAgentsDisable:
		resp, err = s.handleAgentsDisable(ctx, request)
	case schema.ReqMethodAgentsToolsList:
		resp, err = s.handleAgentsToolsList(ctx, request)
	// Permissions（10 个）
	case schema.ReqMethodPermissionsToolsGet, schema.ReqMethodPermissionsToolsSet,
		schema.ReqMethodPermissionsToolsUpdate, schema.ReqMethodPermissionsToolsDelete,
		schema.ReqMethodPermissionsRulesGet, schema.ReqMethodPermissionsRulesCreate,
		schema.ReqMethodPermissionsRulesUpdate, schema.ReqMethodPermissionsRulesDelete,
		schema.ReqMethodPermissionsApprovalOverridesGet, schema.ReqMethodPermissionsApprovalOverridesDelete:
		resp, err = s.handlePermissionsConfig(ctx, request)
	// 聊天中断
	case schema.ReqMethodChatCancel:
		s.handleCancel(ctx, request)
		return // handleCancel 自己写响应
	// 兜底
	default:
		if request.IsStream {
			s.handleStream(ctx, request)
		} else {
			s.handleUnary(ctx, request)
		}
		return // handleUnary/handleStream 自己写响应
	}

	// 5. handler 返回 resp → writeResponse 写入 RecvCh。
	// 出错时统一转成错误响应，让前端能拿到明确的 code 与 message。
	if err != nil {
		logger.Error(logComponent).
			Err(err).
			Str("request_id", request.RequestID).
			Str("method", string(request.ReqMethod)).
			Msg("handler returned error")
		s.writeErrorResponse(request.RequestID, request.ChannelID, err.Error(), "HANDLER_ERROR")
		return
	}
	if resp != nil {
		// V2 agent_ref 回带：出站前请求级回填（Python agent_ws_server.py:2611-2612、
		// 3838-3839 的 `if response.agent_ref is None: response.agent_ref = request.agent_ref`
		// 全局语义，覆盖全部非 personal_context 分发路径；personal_context 在
		// ws_handler 内按 ws_handler.py:97-218 显式携带）。
		if resp.AgentRef == nil {
			resp.AgentRef = request.AgentRef
		}
		s.writeResponse(request.RequestID, request.ChannelID, resp)
	}
}

// writeResponse 构造 E2AResponse wire 通过 sendToGateway 发送。
// 返回 false 表示编码失败或 transport 已关闭/缓冲满（对齐 Python
// _send_runtime_event 的 "发送失败即停止流" 语义）。
func (s *AgentServer) writeResponse(requestID, channelID string, resp *schema.AgentResponse) bool {
	wire := e2a.EncodeAgentResponseForWire(resp, requestID, 0)
	data, err := json.Marshal(wire)
	if err != nil {
		logger.Error(logComponent).Err(err).Str("request_id", requestID).Msg("response JSON coding failed")
		return false
	}
	return s.sendToGateway(data)
}

// writeChunk 构造 E2AResponse chunk wire 通过 sendToGateway 发送。
func (s *AgentServer) writeChunk(requestID, channelID string, chunk *schema.AgentResponseChunk, sequence int, isStream bool) bool {
	wire := e2a.EncodeAgentChunkForWire(chunk, requestID, sequence, isStream)
	data, err := json.Marshal(wire)
	if err != nil {
		logger.Error(logComponent).Err(err).Str("request_id", requestID).Int("sequence", sequence).Msg("streaming chunk JSON encode failed")
		return false
	}
	return s.sendToGateway(data)
}

// sendKeepalive 构造 keepalive chunk 通过 sendToGateway 发送。
// agentRef 为流式请求的 agent_ref（Python self._request.agent_ref，agent_ws_server.py:766-767
// keepalive 分片回填；无请求上下文时传 nil，与 Python agent_ref=None 同义）。
func (s *AgentServer) sendKeepalive(requestID, channelID string, agentRef map[string]any) {
	chunk := schema.NewAgentResponseChunk(requestID, channelID,
		map[string]any{
			"event_type": "keepalive",
		},
	)
	if chunk.AgentRef == nil {
		chunk.AgentRef = agentRef
	}
	s.writeChunk(requestID, channelID, chunk, -1, true)
}

// writeErrorResponse 构造错误 AgentResponse 写入 RecvCh。
func (s *AgentServer) writeErrorResponse(requestID, channelID, errMsg, code string) {
	resp := schema.NewAgentResponse(requestID, channelID,
		schema.WithResponseOK(false),
		schema.WithPayload(map[string]any{
			"error": map[string]any{
				"code":    code,
				"message": errMsg,
			},
		}),
	)
	s.writeResponse(requestID, channelID, resp)
}

// injectACPCapabilities 为 ACP 通道注入客户端能力到 metadata。
// 使用 setdefault 语义：不覆盖已有 acp_client_capabilities 值。
// Python: jiuwenswarm/server/agent_ws_server.py:803-810
// Python: metadata.setdefault("acp_client_capabilities",
//
//	ws_caps or agent_manager.get_client_capabilities("acp"))
//
// ws 层能力缓存经 envelope.Params["client_capabilities"] 等价传入
// （Go ChannelTransport 无 per-ws 状态，能力由请求参数携带）。
func (s *AgentServer) injectACPCapabilities(request *schema.AgentRequest, envelope *e2a.E2AEnvelope) {
	if request.Metadata == nil {
		request.Metadata = make(map[string]any)
	}
	// setdefault 语义：已有 acp_client_capabilities 则不覆盖
	if _, exists := request.Metadata["acp_client_capabilities"]; exists {
		return
	}
	if envelope.Params != nil {
		if caps, ok := envelope.Params["client_capabilities"]; ok {
			request.Metadata["acp_client_capabilities"] = caps
			return
		}
	}
	// fallback 到 agent_manager.get_client_capabilities("acp")
	if s.agentManager != nil {
		if caps := s.agentManager.GetClientCapabilities("acp"); len(caps) > 0 {
			request.Metadata["acp_client_capabilities"] = caps
		}
	}
}

// SendWire personal_context wire 发送面（实现 personalcontext.WireSender；
// Python send_wire_payload(ws, wire) 的对应物，串行化由 sendToGateway 内部保证）
func (s *AgentServer) SendWire(data []byte) bool {
	return s.sendToGateway(data)
}

// notImplementedResponse 返回 NOT_IMPLEMENTED 错误响应（供 stub handler 使用）。
func notImplementedResponse(request *schema.AgentRequest) (*schema.AgentResponse, error) {
	return schema.NewAgentResponse(request.RequestID, request.ChannelID,
		schema.WithResponseOK(false),
		schema.WithPayload(map[string]any{
			"error": map[string]any{
				"code":    errCodeNotImplemented,
				"message": fmt.Sprintf("%s: %s", errMsgNotImplemented, request.ReqMethod),
			},
		}),
	), nil
}
