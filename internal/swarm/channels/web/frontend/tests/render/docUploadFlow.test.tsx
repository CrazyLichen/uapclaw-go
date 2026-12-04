// docUploadFlow.test.tsx DocUploadFlow 渲染测试（31.5m：确认入全局任务队列 + 分区表单）
import { describe, expect, it, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

// 全局任务队列替身（上传执行已迁出弹窗——确认只入队）
vi.mock('../../src/features/knowledge/uploadTasks/uploadTasksState', () => ({
  kbUploadTasks: { enqueue: vi.fn(() => ({ id: 'task-1' })) },
}));

import { DocUploadFlow } from '../../src/features/knowledge/DocUploadFlow';
import { kbUploadTasks } from '../../src/features/knowledge/uploadTasks/uploadTasksState';

const enqueueMocked = vi.mocked(kbUploadTasks.enqueue);
afterEach(() => { cleanup(); vi.clearAllMocks(); });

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

  it('确认入全局任务队列（携带 kbId/kbName/File）；清空清单并回调 onUploaded', async () => {
    const onUploaded = vi.fn();
    render(<DocUploadFlow kbId="k1" kbName="测试库" onUploaded={onUploaded} />);
    const input = screen.getByTestId('doc-upload-input') as HTMLInputElement;
    const file = new File(['abc'], 'a.pdf', { type: 'application/pdf' });
    fireEvent.change(input, { target: { files: [file] } });
    await userEvent.setup().click(screen.getByTestId('doc-upload-confirm-btn'));
    await waitFor(() => expect(enqueueMocked).toHaveBeenCalledTimes(1));
    const [kbId, kbName, f] = enqueueMocked.mock.calls[0] ?? [];
    expect(kbId).toBe('k1');
    expect(kbName).toBe('测试库');
    expect(f).toBe(file);
    expect(typeof enqueueMocked.mock.calls[0]?.[3]).toBe('object'); // override 参数位
    await waitFor(() => expect(onUploaded).toHaveBeenCalledTimes(1));
    // 完成后清单清空、确认按钮禁用（footer 常驻）
    await waitFor(() => expect(screen.getByTestId('doc-upload-confirm-btn')).toBeDisabled());
    expect(screen.queryByText('a.pdf')).toBeNull();
  });

  it('增强分区：开关开启后展示模型/问题数/自定义指令表单', async () => {
    render(<DocUploadFlow kbId="k1" onUploaded={() => undefined} />);
    // 导航到增强分区
    await userEvent.setup().click(screen.getByTestId('doc-upload-nav-enhance'));
    expect(screen.queryByTestId('doc-upload-enhance-model')).toBeNull(); // 默认关闭不展开
    await userEvent.setup().click(screen.getByTestId('doc-upload-enhance-enabled'));
    expect(screen.getByTestId('doc-upload-enhance-model')).toBeInTheDocument();
    expect(screen.getByTestId('doc-upload-enhance-count')).toBeInTheDocument();
    expect(screen.getByTestId('doc-upload-enhance-instructions')).toBeInTheDocument();
  });

  it('图像描述分区：语言枚举四项 + 自动；模型输入默认展开', async () => {
    render(<DocUploadFlow kbId="k1" onUploaded={() => undefined} />);
    await userEvent.setup().click(screen.getByTestId('doc-upload-nav-image'));
    expect(screen.getByTestId('doc-upload-caption-model')).toBeInTheDocument();
    const select = screen.getByTestId('doc-upload-caption-language') as HTMLSelectElement;
    expect(select.options.length).toBe(5); // 自动 + 四枚举
    expect(screen.getByTestId('doc-upload-caption-enabled')).toBeInTheDocument();
  });
});
