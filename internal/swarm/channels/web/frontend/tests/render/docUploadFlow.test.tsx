// docUploadFlow.test.tsx DocUploadFlow 渲染测试（31.5m-ui：确认入全局任务队列
// 新签名 {kbId,kbName,targetFolder,tagIds,processConfig,uploads}；五分区导航
// 对齐 WeKnora navItems；multimodal 模型/语言已暴露）
import { describe, expect, it, vi, afterEach, beforeEach } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

// 全局任务队列替身（上传执行已迁出弹窗——确认只入队）
vi.mock('../../src/features/knowledge/uploadTasks/uploadTasksState', () => ({
  kbUploadTasks: { enqueue: vi.fn() },
}));

// listTags/listDocs 替身（WS 边界替身）
vi.mock('../../src/features/knowledge/api/kbAdminApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../src/features/knowledge/api/kbAdminApi')>();
  return {
    ...actual,
    kbAdminApi: {
      ...actual.kbAdminApi,
      listTags: vi.fn(async () => [{ id: 'tag-1', kb_id: 'k1', name: '合同', created_at: 1 }]),
      listDocs: vi.fn(async () => []),
      createTag: vi.fn(async (_kbId: string, name: string) => ({ id: 'tag-2', kb_id: 'k1', name, created_at: 2 })),
      reparseDoc: vi.fn(async () => ({ id: 'task-9' })),
    },
  };
});

import { DocUploadFlow } from '../../src/features/knowledge/DocUploadFlow';
import { kbUploadTasks } from '../../src/features/knowledge/uploadTasks/uploadTasksState';
import { kbAdminApi } from '../../src/features/knowledge/api/kbAdminApi';

const enqueueMocked = vi.mocked(kbUploadTasks.enqueue);
afterEach(() => { cleanup(); vi.clearAllMocks(); });
beforeEach(() => {
  vi.mocked(kbAdminApi.listTags).mockResolvedValue([{ id: 'tag-1', kb_id: 'k1', name: '合同', created_at: 1 }]);
  vi.mocked(kbAdminApi.listDocs).mockResolvedValue([]);
});

function pickFile() {
  render(<DocUploadFlow kbId="k1" onUploaded={() => undefined} />);
  const input = screen.getByTestId('doc-upload-input') as HTMLInputElement;
  const file = new File(['abc'], 'a.pdf', { type: 'application/pdf' });
  fireEvent.change(input, { target: { files: [file] } });
  return file;
}

describe('DocUploadFlow 渲染与交互', () => {
  it('选文件后清单展示文件名/大小/计数与目标 KB；取消关闭对话框', async () => {
    pickFile();
    expect(screen.getByTestId('doc-upload-confirm')).toBeInTheDocument();
    // 三栏形态：文件清单项（名称+大小）+ 批量计数 + 目标库标签
    expect(screen.getByTestId('doc-upload-count')).toHaveTextContent('1');
    expect(screen.getByText('a.pdf')).toBeInTheDocument();
    expect(screen.getByText('3 B')).toBeInTheDocument();
    expect(screen.getByTestId('doc-upload-destination')).toHaveTextContent('k1');
    await userEvent.setup().click(screen.getByTestId('doc-upload-cancel-btn'));
    // footer 常驻（WeKnora 同款）；取消后清单清空、确认按钮禁用
    await waitFor(() => expect(screen.getByTestId('doc-upload-confirm-btn')).toBeDisabled());
    expect(screen.queryByText('a.pdf')).toBeNull();
  });

  it('确认入全局任务队列（新签名携带 kbId/kbName/File）；清空清单并回调 onUploaded', async () => {
    const onUploaded = vi.fn();
    render(<DocUploadFlow kbId="k1" kbName="测试库" onUploaded={onUploaded} />);
    const input = screen.getByTestId('doc-upload-input') as HTMLInputElement;
    const file = new File(['abc'], 'a.pdf', { type: 'application/pdf' });
    fireEvent.change(input, { target: { files: [file] } });
    await userEvent.setup().click(screen.getByTestId('doc-upload-confirm-btn'));
    await waitFor(() => expect(enqueueMocked).toHaveBeenCalledTimes(1));
    const input0 = enqueueMocked.mock.calls[0]?.[0] as Record<string, unknown>;
    expect(input0.kbId).toBe('k1');
    expect(input0.kbName).toBe('测试库');
    expect(input0.targetFolder).toBe('');
    const uploads = input0.uploads as Array<{ file: File }>;
    expect(uploads[0]?.file).toBe(file);
    expect(typeof input0.processConfig).toBe('object'); // 解析覆盖随批下发
    await waitFor(() => expect(onUploaded).toHaveBeenCalledTimes(1));
    // 完成后清单清空、确认按钮禁用（footer 常驻）
    await waitFor(() => expect(screen.getByTestId('doc-upload-confirm-btn')).toBeDisabled());
    expect(screen.queryByText('a.pdf')).toBeNull();
  });

  it('标签分区：装载库标签、点选指派、行内新建', async () => {
    render(<DocUploadFlow kbId="k1" onUploaded={() => undefined} />);
    // 默认首区 = tags（WeKnora navItems 首项）
    await waitFor(() => expect(screen.getByTestId('doc-upload-tag-tag-1')).toBeInTheDocument());
    await userEvent.setup().click(screen.getByTestId('doc-upload-tag-tag-1'));
    // 新建标签
    await userEvent.setup().type(screen.getByTestId('doc-upload-tag-new-input'), '发票');
    await userEvent.setup().click(screen.getByTestId('doc-upload-tag-new-btn'));
    await waitFor(() => expect(screen.getByTestId('doc-upload-tag-tag-2')).toBeInTheDocument());
  });

  it('问题生成分区：开关开启后展示模型/问题数/自定义指令表单', async () => {
    render(<DocUploadFlow kbId="k1" onUploaded={() => undefined} />);
    await userEvent.setup().click(screen.getByTestId('doc-upload-nav-question'));
    expect(screen.queryByTestId('doc-upload-enhance-model')).toBeNull(); // 默认关闭不展开
    await userEvent.setup().click(screen.getByTestId('doc-upload-enhance-enabled'));
    expect(screen.getByTestId('doc-upload-enhance-model')).toBeInTheDocument();
    expect(screen.getByTestId('doc-upload-enhance-count')).toBeInTheDocument();
    expect(screen.getByTestId('doc-upload-enhance-instructions')).toBeInTheDocument();
  });

  it('图像描述分区：模型/语言可选（31.5m-ui 暴露，语言枚举对齐后端）', async () => {
    render(<DocUploadFlow kbId="k1" onUploaded={() => undefined} />);
    await userEvent.setup().click(screen.getByTestId('doc-upload-nav-multimodal'));
    expect(screen.getByTestId('doc-upload-caption-enabled')).toBeInTheDocument();
    expect(screen.getByTestId('doc-upload-caption-model')).toBeInTheDocument();
    const lang = screen.getByTestId('doc-upload-caption-language') as HTMLSelectElement;
    expect([...lang.options].map((o) => o.value)).toEqual(['', 'chinese', 'english', 'korean', 'russian']);
  });

  it('切分分区：分隔符/token 上限/语言/父子分块可选，预览透传', async () => {
    render(<DocUploadFlow kbId="k1" onUploaded={() => undefined} />);
    await userEvent.setup().click(screen.getByTestId('doc-upload-nav-chunking'));
    expect(screen.getByTestId('doc-upload-separators')).toBeInTheDocument();
    expect(screen.getByTestId('doc-upload-token-limit')).toBeInTheDocument();
    expect(screen.getByTestId('doc-upload-languages')).toBeInTheDocument();
    // 2026-12-19 拍板：新建库默认开启父子分块（对齐系统业务库）——
    // 父块尺寸输入框默认即出现；点击开关为"关闭"语义（输入框随之隐藏）。
    expect(screen.getByTestId('doc-upload-parent-size')).toBeInTheDocument();
    await userEvent.setup().click(screen.getByTestId('doc-upload-parent-child'));
    expect(screen.queryByTestId('doc-upload-parent-size')).toBeNull();
    await userEvent.setup().click(screen.getByTestId('doc-upload-parent-child'));
    expect(screen.getByTestId('doc-upload-parent-size')).toBeInTheDocument();
  });

  it('reparse 模式：源文档面板 + 确认走 reparseDoc 带覆盖', async () => {
    render(<DocUploadFlow kbId="k1" onUploaded={() => undefined} reparseDoc={{ docId: 'doc-1', fileName: '报告.docx' }} />);
    expect(screen.getByTestId('doc-upload-reparse-source')).toHaveTextContent('报告.docx');
    expect(screen.queryByTestId('doc-upload-file-list')).toBeNull();
    await userEvent.setup().click(screen.getByTestId('doc-upload-confirm-btn'));
    await waitFor(() => expect(kbAdminApi.reparseDoc).toHaveBeenCalledWith('doc-1', expect.objectContaining({ chunker: expect.anything(), enhance: expect.anything(), image_caption: expect.anything() })));
  });
});
