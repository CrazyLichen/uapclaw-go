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
 * 0.5.0 用户裁决：扩展链路未实现，侧边栏与主区一并移除"扩展"入口。
 */
export const FEATURE_CONNECTOR_MARKET_UI = false;

/**
 * 技能广场（SkillPanel marketplace 子页签）开关。
 * 0.5.0 用户裁决：技能侧只保留"我的技能"与"技能图谱"。
 */
export const FEATURE_SKILL_MARKET_UI = false;

/**
 * "上传本地技能"入口开关。
 * 后端 /file-api/skills/upload-temp 与 skills.import_upload 未实现（0.5.0 上传 404），
 * 链路补齐前先隐藏入口。
 */
export const FEATURE_SKILL_UPLOAD_UI = false;
