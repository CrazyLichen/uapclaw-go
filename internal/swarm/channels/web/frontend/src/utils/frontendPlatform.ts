export type FrontendPlatform = 'web' | 'harmony';

export type SidebarNavKey =
  | 'chat'
  | 'knowledge'
  | 'skills'
  | 'agents'
  | 'design'
  | 'connectorMarket'
  | 'sessions'
  | 'cron'
  | 'personalContext'
  | 'personalContextSettings'
  | 'settings'
  | 'updatepanel'
  | 'experiments';

export const DEFAULT_FRONTEND_PLATFORM: FrontendPlatform = 'web';

const PLATFORM_ALIASES: Record<string, FrontendPlatform | null> = {
  web: 'web',
  desktop: 'web',
  harmony: 'harmony',
  openharmony: 'harmony',
  default: null,
  production: null,
  development: null,
  test: null,
};

const HIDDEN_NAV_ITEMS_BY_PLATFORM: Record<FrontendPlatform, readonly SidebarNavKey[]> = {
  // 2026-12-20 裁决：connectorMarket 从两平台隐藏名单移除——12-12 自定义 MCP 裁决已放出
  // "扩展（我的MCP）"入口（d11dc62df 开了 flag 但漏删本名单，属残留）；市场族入口仍在
  // ConnectorMarket/index.tsx 内部摘除，仅侧边栏入口恢复。
  web: ['sessions'],
  harmony: ['sessions', 'updatepanel', 'experiments'],
};

export function normalizeFrontendPlatform(value: unknown): FrontendPlatform | null {
  const key = String(value ?? '')
    .trim()
    .toLowerCase();
  if (!key) return null;
  return PLATFORM_ALIASES[key] ?? null;
}

export function resolveFrontendPlatform(...sources: unknown[]): FrontendPlatform {
  for (const source of sources) {
    const platform = normalizeFrontendPlatform(source);
    if (platform) return platform;
  }
  return DEFAULT_FRONTEND_PLATFORM;
}

export function getHiddenNavItemsForPlatform(platform: FrontendPlatform): SidebarNavKey[] {
  return [...HIDDEN_NAV_ITEMS_BY_PLATFORM[platform]];
}

declare global {
  interface Window {
    __JIWEN_PLATFORM__?: string;
  }
}
