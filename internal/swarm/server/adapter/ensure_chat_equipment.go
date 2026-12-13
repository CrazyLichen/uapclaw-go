package adapter

// 会话阶段专家装备热加载门卫。
// 对应 Python: interface_deep.py:2816-2927 _ensure_chat_extensions 及其
// 装卸序助手（:3006 _equipment_would_change / :3033 _unload_agent_template_for_request /
// :3104 _load_agent_template_for_request / :281 _agent_template_version）。
//
// 已登记偏差：
//   - D-eq-3：connector gate 不移植（个人版无 connector 装备面，Python 分支恒空转）。
//   - D-eq-4：plugin_packages 运行时半区不移植（个人版无市场/插件运行时；
//     plugin_names 非空一律拒绝，空集合直通；RSI displaced 面 spec 已定结构性跳过）。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	hres "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/resources"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/equipment"
)

// loadedTemplateEntry 当前挂载的本地专家模板三元组。
// 对齐 Python: _loaded_agent_template (name, record, version)（interface_deep.py:2248）。
type loadedTemplateEntry struct {
	Name    string
	Record  hres.LoadRecord
	Version string
}

// ──────────────────────────── 全局变量 ────────────────────────────
// skipExtensionModes 跳过装备装配的模式（对齐 Python _SKIP_EXTENSION_MODES；
// team.* 模式由 schema.IsTeamMode 统一判定，此处仅保留 auto_harness 单例）。
var skipExtensionModes = map[string]bool{"auto_harness": true}

// ──────────────────────────── 非导出函数 ────────────────────────────
// jsonUnmarshalParams 把 chat.send params（json.RawMessage）还原为 map。
func jsonUnmarshalParams(raw json.RawMessage, out *map[string]any) error {
	return json.Unmarshal(raw, out)
}

// EnsureChatEquipment 会话阶段装备门卫：chat 入口按 agent_template_name
// 热加载/卸载专家模板包（fresh-turn 边界）。
// 对齐 Python: _ensure_chat_extensions(:2816-2927)，成功返回 nil，被拒返回错误。
func (d *DeepAdapter) EnsureChatEquipment(ctx context.Context, req *schema.AgentRequest) error {
	sid := ""
	if req.SessionID != nil {
		sid = *req.SessionID
	}
	params := map[string]any{}
	if len(req.Params) > 0 {
		if err := jsonUnmarshalParams(req.Params, &params); err != nil {
			params = map[string]any{}
		}
	}
	// 分支 1：external-harness 绑定（Python :2821-2862）。
	if d.externalHarnessBinding != nil {
		return d.ensureChatEquipmentExternalBinding(ctx, sid, params)
	}
	// 分支 2：skip modes / team（Python :2870-2872）。
	mode, _ := params["mode"].(string)
	mode = strings.TrimSpace(mode)
	if skipExtensionModes[mode] || schema.IsTeamMode(mode) {
		return nil
	}
	// 步骤 3：三态补齐（Python :2880-2887）——缺省取当前挂载。
	if _, ok := params["agent_template_name"]; !ok {
		if d.loadedAgentTemplate != nil {
			params["agent_template_name"] = d.loadedAgentTemplate.Name
		} else {
			params["agent_template_name"] = ""
		}
	}
	// 步骤 4：resolve runtime id（Python :2889-2893）。
	templateName, _ := params["agent_template_name"].(string)
	templateName = strings.TrimSpace(templateName)
	if templateName != "" {
		resolved, err := equipment.ResolveEquipmentRuntimeID("agent_templates", templateName)
		if err != nil {
			return err
		}
		templateName = resolved
	}
	// 步骤 5：marketplace gate（Python :2947-2957）——模板必须已安装（本地目录存在）。
	if templateName != "" {
		if _, err := equipment.ResolveAgentTemplateDir(templateName); err != nil {
			return fmt.Errorf("agent_template 未安装: %s", templateName)
		}
	}
	// 步骤 6：connector gate——偏差 D-eq-3，不移植。
	// 步骤 7：fresh-turn gate（Python :2927-2938 + :3006 _equipment_would_change）。
	if d.equipmentWouldChange(templateName) {
		if attachGoal, _ := params["attach_goal"].(bool); attachGoal ||
			d.hasRegisteredSessionTasks(sid) {
			return fmt.Errorf("当前会话存在在途请求，装备切换需在新一轮消息边界进行")
		}
	}
	// 步骤 8：transition 卸载序——先卸（版本漂移才卸）再装（Python :3033/:3104）。
	if err := d.unloadAgentTemplateForRequest(ctx, templateName); err != nil {
		return err
	}
	if _, _, err := d.loadAgentTemplateForRequest(ctx, templateName); err != nil {
		return err
	}
	// 步骤 9：save equipment（Python :2920-2927；plugin 半区偏差 D-eq-4 恒空）。
	d.saveSessionEquipment(ctx, sid, sessionEquipmentSnapshot{
		AgentTemplateName: templateName,
		PluginNames:       []string{},
		MCP:               nil,
	})
	return nil
}

// ensureChatEquipmentExternalBinding external-harness 绑定分支。
// 对齐 Python: :2821-2862——拒绝 plugin_names；绑定名一致校验；save equipment。
func (d *DeepAdapter) ensureChatEquipmentExternalBinding(_ context.Context, sid string, params map[string]any) error {
	if nonEmptyStringList(params["plugin_names"]) {
		return fmt.Errorf("External Harness agent_template does not support plugins")
	}
	requestedName, _ := params["agent_template_name"].(string)
	requestedName = strings.TrimSpace(requestedName)
	if requestedName == "" {
		return fmt.Errorf("当前会话已绑定三方专家，请新建会话后切换专家")
	}
	resolved, err := equipment.ResolveEquipmentRuntimeID("agent_templates", requestedName)
	if err != nil {
		return err
	}
	if resolved != d.externalHarnessBinding.AgentTemplateName {
		return fmt.Errorf("当前会话已绑定其他三方专家；请新建会话后切换专家")
	}
	// marketplace/connector gate：偏差 D-eq-3/D-eq-4——绑定创建期已校验模板在位，直通。
	d.saveSessionEquipment(context.Background(), sid, sessionEquipmentSnapshot{
		AgentTemplateName: d.externalHarnessBinding.AgentTemplateName,
		PluginNames:       []string{},
		MCP:               nil,
	})
	return nil
}

// equipmentWouldChange 传入装备与当前挂载是否不同。
// 对齐 Python: :3006-3021 _equipment_would_change（None 与 "" 同为空态）。
func (d *DeepAdapter) equipmentWouldChange(name string) bool {
	current := ""
	if d.loadedAgentTemplate != nil {
		current = d.loadedAgentTemplate.Name
	}
	return name != current
}

// unloadAgentTemplateForRequest 切换/清空/版本漂移时卸载当前专家。
// 对齐 Python: :3033-3050 _unload_agent_template_for_request——同名同版本不卸。
func (d *DeepAdapter) unloadAgentTemplateForRequest(ctx context.Context, name string) error {
	if d.loadedAgentTemplate == nil {
		return nil
	}
	current := d.loadedAgentTemplate
	if name != "" && name == current.Name {
		pkgDir, err := equipment.ResolveAgentTemplateDir(name)
		if err == nil {
			desired, verErr := agentTemplateVersion(pkgDir)
			if verErr == nil && desired == current.Version {
				return nil
			}
		}
	}
	if d.instance != nil {
		if _, err := d.instance.UnloadExtension(ctx, current.Record); err != nil {
			logger.Error(logComponent).Err(err).
				Str("template", current.Name).Msg("unload agent template failed")
			return fmt.Errorf("unload agent template failed: %w", err)
		}
	}
	d.loadedAgentTemplate = nil
	return nil
}

// loadAgentTemplateForRequest 名字或版本漂移时装载专家模板包。
// 对齐 Python: :3104-3125 _load_agent_template_for_request——空名直通；同名同版本幂等。
func (d *DeepAdapter) loadAgentTemplateForRequest(ctx context.Context, name string) (*hres.LoadRecord, string, error) {
	if name == "" {
		return nil, "", nil
	}
	pkgDir, err := equipment.ResolveAgentTemplateDir(name)
	if err != nil {
		return nil, "", err
	}
	desired, verErr := agentTemplateVersion(pkgDir)
	if verErr != nil {
		desired = ""
	}
	if d.loadedAgentTemplate != nil &&
		d.loadedAgentTemplate.Name == name &&
		d.loadedAgentTemplate.Version == desired {
		entry := d.loadedAgentTemplate
		return &entry.Record, desired, nil
	}
	if d.instance == nil {
		return nil, "", fmt.Errorf("DeepAgent instance not ready for equipment load")
	}
	record, err := d.instance.LoadAgentTemplate(ctx, pkgDir, nil)
	if err != nil {
		logger.Error(logComponent).Err(err).
			Str("template", name).Str("pkg_dir", pkgDir).Msg("load agent template failed")
		return nil, "", err
	}
	d.loadedAgentTemplate = &loadedTemplateEntry{Name: name, Record: *record, Version: desired}
	logger.Info(logComponent).
		Str("template", name).Str("version", desired).Str("load_id", record.LoadID).
		Msg("[equipment] agent template loaded")
	return record, desired, nil
}

// agentTemplateVersion 从 manifest 卡片读专家版本，读不到返回空串。
// 对齐 Python: :281-288 _agent_template_version。
func agentTemplateVersion(pkgDir string) (string, error) {
	card, err := hres.LoadAgentTemplateCard(pkgDir + "/manifest.json")
	if err != nil {
		return "", err
	}
	return card.Version, nil
}

// nonEmptyStringList 判断参数是否为非空字符串列表。
func nonEmptyStringList(raw any) bool {
	list, ok := raw.([]any)
	if !ok {
		return false
	}
	for _, item := range list {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}
