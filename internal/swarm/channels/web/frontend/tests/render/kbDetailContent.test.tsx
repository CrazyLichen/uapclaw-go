// kbDetailContent.test.tsx KBDetailContent 渲染测试（31.5w-fix 回归）：
// 挂载必须拉取文档列表（31.5 收编摘除 kb.task.event 推送面时挂载 kb.doc.list
// 一并丢失——刷新进入页面左侧文件树恒空，"任务在、文档无"假象）。
import { describe, expect, it, vi, afterEach, beforeEach } from 'vitest';
import { cleanup, render, screen, waitFor } from '@testing-library/react';

// svg 组件替身（vitest jsdom 下 svg?react 资产解析不生产化——渲染占位即可）；
// vi.mock 调用被提升且路径必须静态字面量——工厂函数经 vi.hoisted 提升共享
const { nullSvg } = vi.hoisted(() => ({ nullSvg: () => ({ default: () => null }) }));
vi.mock('/src/assets/agent-management/file-copy.svg?react', nullSvg);
vi.mock('/src/assets/file-preview/archive.svg?react', nullSvg);
vi.mock('/src/assets/file-preview/audio.svg?react', nullSvg);
vi.mock('/src/assets/file-preview/code.svg?react', nullSvg);
vi.mock('/src/assets/file-preview/data.svg?react', nullSvg);
vi.mock('/src/assets/file-preview/image.svg?react', nullSvg);
vi.mock('/src/assets/file-preview/markdown.svg?react', nullSvg);
vi.mock('/src/assets/file-preview/ppt.svg?react', nullSvg);
vi.mock('/src/assets/file-preview/table.svg?react', nullSvg);
vi.mock('/src/assets/file-preview/text.svg?react', nullSvg);
vi.mock('/src/assets/file-preview/unknown.svg?react', nullSvg);
vi.mock('/src/assets/file-preview/video.svg?react', nullSvg);
vi.mock('/src/assets/file-preview/word.svg?react', nullSvg);
vi.mock('/src/assets/work-mode/arrow-left.svg?react', nullSvg);
vi.mock('/src/assets/work-mode/arrow-right.svg?react', nullSvg);
vi.mock('/src/assets/work-mode/collapse.svg?react', nullSvg);
vi.mock('/src/assets/work-mode/folder-fold.svg?react', nullSvg);
vi.mock('/src/assets/work-mode/folder.svg?react', nullSvg);
// DocContentPanel 重链替身（本测试只回归左侧树挂载加载，不进预览三视图）
vi.mock('../../src/features/knowledge/DocContentPanel', () => ({
  DocContentPanel: () => null,
  canPreviewOf: () => true,
}));

// WS 边界替身（kbAdminApi）
vi.mock('../../src/features/knowledge/api/kbAdminApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../src/features/knowledge/api/kbAdminApi')>();
  return {
    ...actual,
    kbAdminApi: {
      ...actual.kbAdminApi,
      getKB: vi.fn(async () => ({ id: 'kb-1', name: '诊断库', type: 'document', config_json: '{}' })),
      listDocs: vi.fn(async () => [
        {
          id: 'doc-1', kb_id: 'kb-1', file_name: '接口文档.docx', parse_status: 'completed',
          created_at: 1, updated_at: 1,
        },
        {
          id: 'doc-2', kb_id: 'kb-1', file_name: '解析中.docx', parse_status: 'processing',
          created_at: 2, updated_at: 2,
        },
      ]),
      taskProgress: vi.fn(async () => [
        { id: 'task-1', kb_id: 'kb-1', doc_id: 'doc-2', status: 'processing', progress: 75, stage_desc: 'embedding' },
      ]),
      getGlobalDefaults: vi.fn(async () => ({
        embed: { api_key: 'k', base_url: 'https://global-embed:8000', model: 'global-bge-large' },
        rerank: { api_key: '', base_url: '', model: '' },
      })),
    },
  };
});

import { KBDetailContent } from '../../src/features/knowledge/KBDetailContent';
import { kbAdminApi } from '../../src/features/knowledge/api/kbAdminApi';

afterEach(() => { cleanup(); vi.clearAllMocks(); });

describe('KBDetailContent 挂载加载回归', () => {
  beforeEach(() => {
    vi.mocked(kbAdminApi.getKB).mockResolvedValue({ id: 'kb-1', name: '诊断库', type: 'document', config_json: '{}' } as never);
    vi.mocked(kbAdminApi.listDocs).mockResolvedValue([
      { id: 'doc-1', kb_id: 'kb-1', file_name: '接口文档.docx', parse_status: 'completed', created_at: 1, updated_at: 1 },
      { id: 'doc-2', kb_id: 'kb-1', file_name: '解析中.docx', parse_status: 'processing', created_at: 2, updated_at: 2 },
    ] as never);
    vi.mocked(kbAdminApi.taskProgress).mockResolvedValue([
      { id: 'task-1', kb_id: 'kb-1', doc_id: 'doc-2', status: 'processing', progress: 75, stage_desc: 'embedding' },
    ] as never);
    vi.mocked(kbAdminApi.getGlobalDefaults).mockResolvedValue({
      embed: { api_key: 'k', base_url: 'https://global-embed:8000', model: 'global-bge-large' },
      rerank: { api_key: '', base_url: '', model: '' },
    });
  });

  it('挂载即拉取 kb.doc.list（回归：31.5 收编丢失挂载加载）', async () => {
    render(<KBDetailContent kbId="kb-1" onBack={() => undefined} />);
    await waitFor(() => {
      expect(vi.mocked(kbAdminApi.listDocs)).toHaveBeenCalledWith('kb-1');
    });
    // 任务轮询独立存活（既有行为不变）
    await waitFor(() => {
      expect(vi.mocked(kbAdminApi.taskProgress)).toHaveBeenCalled();
    });
  });

  it('文档列表加载后左侧文件树渲染文档行（含解析中徽标）', async () => {
    render(<KBDetailContent kbId="kb-1" onBack={() => undefined} />);
    await waitFor(() => {
      expect(screen.getByText('接口文档.docx')).toBeInTheDocument();
    });
    expect(screen.getByText('解析中.docx')).toBeInTheDocument();
    // 解析中任务进度徽标（⟳ 75% 标题栏形态/树内 ⟳ 均可——至少渲染出活动态标记）
    await waitFor(() => {
      expect(screen.getAllByText(/⟳/).length).toBeGreaterThan(0);
    });
  });

  it('embedding 留空回显全局默认（31.5a 拍板 9 展示层对齐——跟随全局标记）', async () => {
    // 库 config_json 无 embedding 段 → 详情配置回显 kb.global.defaults 值
    vi.mocked(kbAdminApi.getKB).mockResolvedValue({ id: 'kb-1', name: '诊断库', type: 'document', config_json: '{}' } as never);
    render(<KBDetailContent kbId="kb-1" onBack={() => undefined} />);
    await waitFor(() => {
      expect(screen.getByText(/global-bge-large（跟随全局）/)).toBeInTheDocument();
      expect(screen.getByText('https://global-embed:8000')).toBeInTheDocument();
    });
    expect(vi.mocked(kbAdminApi.getGlobalDefaults)).toHaveBeenCalled();
  });

  it('任务引用的文档不在列表 → 上传落地补拉 reload（31.5w-fix④ as-files-land）', async () => {
    // 文档行尚未落库（上传弹窗 onUploaded 即刻 reload 的竞态形态）：
    // 列表只有 doc-1，任务轮询先看到 doc-3 的任务 → 应触发二次 listDocs
    vi.mocked(kbAdminApi.listDocs).mockResolvedValue([
      { id: 'doc-1', kb_id: 'kb-1', file_name: '已有文档.docx', parse_status: 'completed', created_at: 1, updated_at: 1 },
    ] as never);
    vi.mocked(kbAdminApi.taskProgress).mockResolvedValue([
      { id: 'task-9', kb_id: 'kb-1', doc_id: 'doc-3', status: 'processing', progress: 10, stage_desc: 'parsing' },
    ] as never);
    render(<KBDetailContent kbId="kb-1" onBack={() => undefined} />);
    await waitFor(() => {
      // 初载 1 次 + 任务发现新文档补拉 ≥1 次
      expect(vi.mocked(kbAdminApi.listDocs).mock.calls.length).toBeGreaterThanOrEqual(2);
    });
    await waitFor(() => {
      expect(screen.getByText('已有文档.docx')).toBeInTheDocument();
    });
  });
});
