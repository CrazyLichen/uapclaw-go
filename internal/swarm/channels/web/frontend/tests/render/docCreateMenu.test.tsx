// docCreateMenu.test.tsx DocCreateMenu 渲染测试（下拉展开/URL 导入派发/手动导入派发/重复提示）
import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { DocCreateMenu } from '../../src/features/knowledge/DocCreateMenu';

afterEach(cleanup);

describe('DocCreateMenu 渲染', () => {
  it('点击展开：导入网页/手写 Markdown 两项可见（上传项裁剪 D-30-9a-1）', () => {
    render(<DocCreateMenu kbId="k1" onImported={() => undefined} />);
    expect(screen.queryByTestId('doc-create-url-item')).toBeNull();
    fireEvent.click(screen.getByTestId('doc-create-toggle'));
    expect(screen.getByTestId('doc-create-url-item')).toBeInTheDocument();
    expect(screen.getByTestId('doc-create-manual-item')).toBeInTheDocument();
  });

  it('URL 导入：非法 URL 显示校验错误不派发；合法 URL 派发 onImportUrl 后收起', async () => {
    const onImportUrl = vi.fn(async () => undefined);
    const onImported = vi.fn();
    render(<DocCreateMenu kbId="k1" onImported={onImported} onImportUrl={onImportUrl} />);
    fireEvent.click(screen.getByTestId('doc-create-toggle'));
    fireEvent.click(screen.getByTestId('doc-create-url-item'));
    fireEvent.change(screen.getByTestId('doc-create-url-input'), { target: { value: 'not-a-url' } });
    fireEvent.click(screen.getByTestId('doc-create-url-submit'));
    expect(onImportUrl).not.toHaveBeenCalled();
    expect(screen.getByTestId('doc-create-error')).toBeInTheDocument();
    fireEvent.change(screen.getByTestId('doc-create-url-input'), { target: { value: 'https://example.com' } });
    fireEvent.click(screen.getByTestId('doc-create-url-submit'));
    await waitFor(() => expect(onImportUrl).toHaveBeenCalledWith('https://example.com'));
    await waitFor(() => expect(onImported).toHaveBeenCalledTimes(1));
    expect(screen.queryByTestId('doc-create-url-pane')).toBeNull();
  });

  it('URL 导入：父级抛 DOC_DUPLICATE 错误保留打开态并显示重复提示', async () => {
    const onImportUrl = vi.fn(async () => { throw { message: 'dup', error_code: 'DOC_DUPLICATE' }; });
    render(<DocCreateMenu kbId="k1" onImported={() => undefined} onImportUrl={onImportUrl} />);
    fireEvent.click(screen.getByTestId('doc-create-toggle'));
    fireEvent.click(screen.getByTestId('doc-create-url-item'));
    fireEvent.change(screen.getByTestId('doc-create-url-input'), { target: { value: 'https://example.com' } });
    fireEvent.click(screen.getByTestId('doc-create-url-submit'));
    await waitFor(() => expect(screen.getByTestId('doc-create-error')).toHaveTextContent('重复'));
    expect(screen.getByTestId('doc-create-url-pane')).toBeInTheDocument();
  });

  it('手动 Markdown：标题推断文件名派发 onImportManual', async () => {
    const onImportManual = vi.fn(async () => undefined);
    render(<DocCreateMenu kbId="k1" onImported={() => undefined} onImportManual={onImportManual} />);
    fireEvent.click(screen.getByTestId('doc-create-toggle'));
    fireEvent.click(screen.getByTestId('doc-create-manual-item'));
    fireEvent.change(screen.getByTestId('doc-create-manual-title'), { target: { value: '安装指南' } });
    fireEvent.change(screen.getByTestId('doc-create-manual-content'), { target: { value: '# step' } });
    fireEvent.click(screen.getByTestId('doc-create-manual-submit'));
    await waitFor(() => expect(onImportManual).toHaveBeenCalledWith({ file_name: '安装指南.md', content: '# step' }));
  });

  it('父级传入 duplicate 错误时直接展示提示', () => {
    render(<DocCreateMenu kbId="k1" onImported={() => undefined} error={{ message: 'dup', error_code: 'DOC_DUPLICATE' }} />);
    expect(screen.getByTestId('doc-create-error')).toHaveTextContent('重复');
  });

  it('后端自由文本错误原样展示，不误走 i18n 键路径（启发式修复回归）', async () => {
    const onImportUrl = vi.fn(async () => { throw new Error('duplicate'); });
    render(<DocCreateMenu kbId="k1" onImported={() => undefined} onImportUrl={onImportUrl} />);
    fireEvent.click(screen.getByTestId('doc-create-toggle'));
    fireEvent.click(screen.getByTestId('doc-create-url-item'));
    fireEvent.change(screen.getByTestId('doc-create-url-input'), { target: { value: 'https://example.com' } });
    fireEvent.click(screen.getByTestId('doc-create-url-submit'));
    await waitFor(() => expect(screen.getByTestId('doc-create-error')).toHaveTextContent('duplicate'));
    expect(screen.getByTestId('doc-create-error')).not.toHaveTextContent('重复');
  });

  it('后端其他 error_code 原样展示码文本', () => {
    render(<DocCreateMenu kbId="k1" onImported={() => undefined} error={{ message: '', error_code: 'KB_NOT_FOUND' }} />);
    expect(screen.getByTestId('doc-create-error')).toHaveTextContent('KB_NOT_FOUND');
  });
});
