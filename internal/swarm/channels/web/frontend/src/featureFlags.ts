/**
 * 前端功能开关（集中管理，便于按构建裁剪 UI）
 */
// 2026-11-27 用户裁决：桌面/自托管分发无应用内更新链路，移除更新页签
export const FEATURE_APP_UPDATER_UI = false;

/**
 * 个人上下文（主动上下文）UI 开关。
 * 上下文图谱 + 上下文内容 + 上下文设置三个面板的统一可插拔门控；
 * false 时从侧边栏与主区移除全部个人上下文入口。
 */
export const FEATURE_PERSONAL_CONTEXT_UI = true;

/**
 * 扩展市场（connectorMarket）UI 开关。
 * 2026-12-12 用户裁决：自定义 MCP 连接器面落地（mcp.* 8 方法 + registry），
 * 放出"扩展"入口；仅"我的MCP"，广场/插件/安装/OAuth 入口隐藏
 * （spec 偏差 b-skip-1/b-inst-1，见 docs/superpowers/specs/2026-12-12-custom-mcp-connector-design.md）。
 */
export const FEATURE_CONNECTOR_MARKET_UI = true;

/**
 * 技能广场（SkillPanel marketplace 子页签）开关。
 * 0.5.0 用户裁决：技能侧只保留"我的技能"与"技能图谱"。
 */
export const FEATURE_SKILL_MARKET_UI = false;

