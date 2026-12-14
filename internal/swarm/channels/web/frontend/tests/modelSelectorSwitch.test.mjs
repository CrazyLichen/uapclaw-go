import assert from 'node:assert/strict';
import test from 'node:test';
import { build } from 'esbuild';
import { act, createElement } from 'react';
import { createRoot } from 'react-dom/client';
import { JSDOM } from 'jsdom';

const dom = new JSDOM('<!doctype html><html><body></body></html>', { url: 'http://localhost/' });
for (const [key, value] of Object.entries({
  window: dom.window, document: dom.window.document, navigator: dom.window.navigator,
  localStorage: dom.window.localStorage, CustomEvent: dom.window.CustomEvent,
  MutationObserver: dom.window.MutationObserver, Element: dom.window.Element,
  HTMLElement: dom.window.HTMLElement,
  IS_REACT_ACT_ENVIRONMENT: true,
})) {
  Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });
}
window.requestAnimationFrame = (cb) => { cb(0); return 0; };
window.cancelAnimationFrame = () => {};

// 记录发往后端的 RPC（session.selection.set 等）
const rpcCalls = [];
const rpcResponses = new Map();

await build({
  entryPoints: ['src/components/ChatPanel/ChatModelSelector.tsx', 'src/stores/sessionStore.ts'],
  outdir: 'node_modules/.cache/model-selector-switch',
  splitting: true,
  bundle: true,
  platform: 'node',
  format: 'esm',
  packages: 'external',
  jsx: 'automatic',
  define: { 'import.meta.env': '{}', 'import.meta.glob': 'globalThis.modelSel.glob' },
  loader: { '.css': 'empty', '.svg': 'empty', '.png': 'dataurl' },
  plugins: [{
    name: 'webclient-mock',
    setup(builder) {
      const mocks = {
        webClient: `
          export const webClient = { on: () => () => {}, request: (...args) => globalThis.modelSel.rpc(...args) };
          export async function webRequest(...args) { return globalThis.modelSel.rpc(...args); }
          export const requestAgentDetail = (...args) => globalThis.modelSel.rpc('agent.detail', ...args);
          export const requestPhaseAgents = (...args) => globalThis.modelSel.rpc('agent.phase_agents', ...args);`,
        i18n: 'export default { t: (k, v) => k, language: "en", on: () => {} };',
        'react-i18next':
          'export const useTranslation = () => ({t: globalThis.modelSel.t});',
      };
      builder.onResolve({ filter: /.*/ }, (args) => {
        if (args.path.endsWith('services/webClient')) return { path: 'webClient', namespace: 'mock' };
        if (args.path.endsWith('assets/providers/index.ts') || args.path.endsWith('assets/settings/index.ts')) {
          return { path: 'assets-empty', namespace: 'mock' };
        }
        if (args.path === '../i18n' || args.path === '../../i18n' || args.path.endsWith('/i18n')) {
          return { path: 'i18n', namespace: 'mock' };
        }
        if (args.path === 'react-i18next') return { path: 'react-i18next', namespace: 'mock' };
        return undefined;
      });
      builder.onLoad({ filter: /.*/, namespace: 'mock' }, (args) => ({
        contents: args.path === 'assets-empty' ? 'export default {};' : mocks[args.path],
        loader: 'js',
        resolveDir: process.cwd(),
      }));
    },
  }],
});

globalThis.modelSel = {
  glob: () => () => ({}),
  rpc: async (method, params) => {
    rpcCalls.push({ method, params });
    const respond = rpcResponses.get(method);
    if (respond) return respond(params);
    return { ok: true };
  },
  t: (key) => key,
};

const bundle = await import('../node_modules/.cache/model-selector-switch/stores/sessionStore.js');
const selectorBundle = await import('../node_modules/.cache/model-selector-switch/components/ChatPanel/ChatModelSelector.js');
const { default: ChatModelSelector } = selectorBundle;
const { useSessionStore } = bundle;

const MODELS = [
  { model_id: 'mdl_m1', model_name: 'm1', is_default: true },
  { model_id: 'mdl_m2', model_name: 'm2', is_default: false },
];

function setupSession(sessionId, selection) {
  const store = useSessionStore.getState();
  store.setAvailableModels(MODELS, 'm1');
  store.setCurrentSession({
    session_id: sessionId,
    mode: 'agent',
    ...(selection ? { model_selection: selection } : {}),
  });
  useSessionStore.setState({ chatAvailableModels: MODELS });
}

async function mount(sessionId) {
  const container = document.createElement('div');
  document.body.appendChild(container);
  const root = createRoot(container);
  await act(async () => {
    root.render(createElement(ChatModelSelector, { sessionId }));
  });
  return { container, root };
}

function displayedLabel(container) {
  const el = container.querySelector('[data-testid="chat-panel-model-selector-label"]');
  return el ? el.textContent : null;
}

async function clickModel(container, root, modelName) {
  // 打开下拉
  const trigger = container.querySelector('[data-testid="chat-panel-model-selector-trigger"]');
  assert.ok(trigger, '模型选择器触发元素未渲染');
  await act(async () => {
    trigger.dispatchEvent(new dom.window.MouseEvent('click', { bubbles: true }));
  });
  // 菜单项：找含目标模型名的可点元素
  const items = Array.from(document.body.querySelectorAll('button, [role="menuitem"], li, div'))
    .filter((el) => el.textContent.trim() === modelName && el.closest('div[class*="menu"], ul, [class*="popup"]'));
  assert.ok(items.length > 0, `菜单中未找到模型 ${modelName}；菜单内容: ${document.body.textContent.slice(0, 500)}`);
  await act(async () => {
    items[items.length - 1].dispatchEvent(new dom.window.MouseEvent('click', { bubbles: true }));
  });
}

function runtime(sessionId) {
  return useSessionStore.getState().runtimes[sessionId];
}

async function runSwitchFlow(t) {
  const sessionId = 'sess_ui';
  setupSession(sessionId, { type: 'model', id: 'mdl_m1' });
  const { container, root } = await mount(sessionId);

  assert.equal(displayedLabel(document.body), 'm1', `初始显示应为 m1，实际: ${displayedLabel(document.body)}`);

  // 第一次切换 m1 → m2
  await clickModel(container, root, 'm2');
  assert.equal(
    displayedLabel(document.body), 'm2',
    `点击切换后显示应为 m2（缺陷症状：显示仍旧值）实际: ${displayedLabel(document.body)}`,
  );
  const setCalls = rpcCalls.filter((c) => c.method === 'session.selection.set');
  assert.equal(setCalls.length, 1, `应发出 1 次 session.selection.set，实际 ${JSON.stringify(rpcCalls)}`);
  assert.equal(setCalls[0].params.model_selection.id, 'mdl_m2');

  // 模拟轮次结束后的 get_metadata 回填（后端已确认为 m2）
  await act(async () => {
    useSessionStore.getState().setCurrentSession({
      session_id: sessionId, mode: 'agent',
      model_selection: { type: 'model', id: 'mdl_m2' },
    });
  });
  assert.equal(displayedLabel(document.body), 'm2', `回填后显示应保持 m2，实际: ${displayedLabel(document.body)}`);

  // 切回 m1（复现"反复切换不一致"）
  rpcCalls.length = 0;
  await clickModel(container, root, 'm1');
  assert.equal(
    displayedLabel(document.body), 'm1',
    `切回后显示应为 m1，实际: ${displayedLabel(document.body)}`,
  );
  const back = rpcCalls.filter((c) => c.method === 'session.selection.set');
  assert.equal(back.length, 1, '切回应再次发出 session.selection.set');
  assert.equal(back[0].params.model_selection.id, 'mdl_m1');

  await act(async () => root.unmount());
  container.remove();
}

test('界面切换模型：显示与后端写链一致（点击即换、反复切换一致）', async () => {
  await runSwitchFlow();
});
