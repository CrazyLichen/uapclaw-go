// setup.ts 渲染测试全局 setup：jest-dom 断言 + react-i18next 透传 mock（t 返回 key）。
// 组件测试不加载真实 i18n 资源（i18n 初始化属应用装配，非组件职责）。
import '@testing-library/jest-dom/vitest';
import { vi } from 'vitest';

vi.mock('react-i18next', () => ({
  useTranslation: () => ({
    t: (key: string, opts?: Record<string, unknown>) => {
      // 插值参数以 key?p=v 形式透传，便于断言
      if (opts && typeof opts === 'object') {
        const qs = Object.entries(opts)
          .filter(([k]) => k !== 'defaultValue')
          .map(([k, v]) => `${k}=${String(v)}`)
          .join('&');
        if (qs) return `${key}?${qs}`;
        const dv = (opts as { defaultValue?: unknown }).defaultValue;
        return dv !== undefined ? String(dv) : key;
      }
      return key;
    },
  }),
  Trans: ({ children }: { children?: React.ReactNode }) => children ?? null,
  initReactI18next: { type: '3rdParty', init: () => undefined },
}));
