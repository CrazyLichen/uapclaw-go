// docUploadFlow.test.tsx DocUploadFlow 渲染测试（确认对话框/上传进度/错误清理）
import { describe, expect, it, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

vi.mock('../../src/features/knowledge/uploadFlow', () => ({
  uploadFile: vi.fn(),
}));

import { DocUploadFlow } from '../../src/features/knowledge/DocUploadFlow';
import { uploadFile } from '../../src/features/knowledge/uploadFlow';

const mocked = vi.mocked(uploadFile);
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
    // 31.5h 三栏形态：文件清单项（名称+大小）+ 批量计数 + 目标库标签
    expect(screen.getByTestId('doc-upload-count')).toHaveTextContent('1');
    expect(screen.getByText('a.pdf')).toBeInTheDocument();
    expect(screen.getByText('3 B')).toBeInTheDocument();
    expect(screen.getByTestId('doc-upload-destination')).toHaveTextContent('k1');
    await userEvent.setup().click(screen.getByTestId('doc-upload-cancel-btn'));
    // 31.5h：footer 常驻（WeKnora 同款）；取消后清单清空、确认按钮禁用
    await waitFor(() => expect(screen.getByTestId('doc-upload-confirm-btn')).toBeDisabled());
    expect(screen.queryByText('a.pdf')).toBeNull();
  });

  it('确认触发 uploadFile 分帧链（携带 kbId 与 File、onProgress）；成功回调 onUploaded 并清空对话框', async () => {
    const onUploaded = vi.fn();
    mocked.mockImplementation(async () => undefined);
    render(<DocUploadFlow kbId="k1" onUploaded={onUploaded} />);
    const input = screen.getByTestId('doc-upload-input') as HTMLInputElement;
    const file = new File(['abc'], 'a.pdf', { type: 'application/pdf' });
    fireEvent.change(input, { target: { files: [file] } });
    await userEvent.setup().click(screen.getByTestId('doc-upload-confirm-btn'));
    await waitFor(() => expect(mocked).toHaveBeenCalledTimes(1));
    const [kbId, f, opts] = mocked.mock.calls[0];
    expect(kbId).toBe('k1');
    expect(f).toBe(file);
    expect(typeof (opts as { onProgress: unknown }).onProgress).toBe('function');
    await waitFor(() => expect(onUploaded).toHaveBeenCalledTimes(1));
    // 31.5h：完成后清单清空、确认按钮禁用（footer 常驻）
    await waitFor(() => expect(screen.getByTestId('doc-upload-confirm-btn')).toBeDisabled());
    expect(screen.queryByText('a.pdf')).toBeNull();
  });

  it('上传失败展示错误且对话框保留（便于重试）', async () => {
    mocked.mockRejectedValue(new Error('UPLOAD_CHANNEL_BUSY'));
    render(<DocUploadFlow kbId="k1" onUploaded={() => undefined} />);
    const input = screen.getByTestId('doc-upload-input') as HTMLInputElement;
    fireEvent.change(input, { target: { files: [new File(['x'], 'a.pdf')] } });
    await userEvent.setup().click(screen.getByTestId('doc-upload-confirm-btn'));
    await waitFor(() => expect(screen.getByTestId('doc-upload-error')).toHaveTextContent('UPLOAD_CHANNEL_BUSY'));
    expect(screen.getByTestId('doc-upload-confirm')).toBeInTheDocument();
  });

  it('上传中确认按钮禁用（progress 非空时 disabled）', async () => {
    let resolveUpload: (() => void) | undefined;
    mocked.mockImplementation(() => new Promise<void>((res) => { resolveUpload = res; }));
    render(<DocUploadFlow kbId="k1" onUploaded={() => undefined} />);
    const input = screen.getByTestId('doc-upload-input') as HTMLInputElement;
    fireEvent.change(input, { target: { files: [new File(['x'], 'a.pdf')] } });
    const btn = screen.getByTestId('doc-upload-confirm-btn') as HTMLButtonElement;
    expect(btn.disabled).toBe(false);
    await userEvent.setup().click(btn);
    await waitFor(() => expect(btn.disabled).toBe(true));
    resolveUpload?.();
  });
});
