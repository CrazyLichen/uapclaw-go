// vitest.config.ts 30.8 组件渲染测试配置（jsdom + RTL；生产构建仍走 vite.config.ts）
import { defineConfig } from 'vitest/config';
import react from '@vitejs/plugin-react';

export default defineConfig({
  plugins: [react()],
  test: {
    environment: 'jsdom',
    globals: false,
    setupFiles: ['tests/render/setup.ts'],
    include: ['tests/render/**/*.test.tsx', 'tests/sourceLocate/**/*.test.ts'],
    css: false,
  },
});
