// kbSettingsDialog.test.tsx KBSettingsDialog 渲染测试（页签切换/保存派发/重解析确认/画像/关闭）
import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { KBSettingsDialog } from '../../src/features/knowledge/KBSettingsDialog';

afterEach(cleanup);

const kb = {
  id: 'k1', name: '库名', description: '旧描述', type: 'document',
  config_json: JSON.stringify({ embedding: { model: 'm1' }, chunker: { type: 'char', chunk_size: 500, chunk_overlap: 50 }, retrieval: {} }),
  folder_path: 'docs', pinned: false, created_at: 1, updated_at: 2,
};

function renderDlg(overrides: Partial<Parameters<typeof KBSettingsDialog>[0]> = {}) {
  return render(<KBSettingsDialog
    kb={kb}
    onClose={overrides.onClose ?? (() => undefined)}
    onSaveBasic={overrides.onSaveBasic ?? vi.fn()}
    onSetConfig={overrides.onSetConfig ?? vi.fn()}
    onGenerateProfile={overrides.onGenerateProfile ?? vi.fn()}
  />);
}

describe('KBSettingsDialog 渲染', () => {
  it('默认基本信息页签预填名称/描述/folder_path；保存回调 onSaveBasic 派发新值', () => {
    const onSaveBasic = vi.fn();
    renderDlg({ onSaveBasic });
    expect((screen.getByTestId('kb-settings-name') as HTMLInputElement).value).toBe('库名');
    expect((screen.getByTestId('kb-settings-description') as HTMLTextAreaElement).value).toBe('旧描述');
    expect((screen.getByTestId('kb-settings-folder') as HTMLInputElement).value).toBe('docs');
    fireEvent.change(screen.getByTestId('kb-settings-name'), { target: { value: '新名' } });
    fireEvent.click(screen.getByTestId('kb-settings-basic-save'));
    expect(onSaveBasic).toHaveBeenCalledTimes(1);
    expect(onSaveBasic.mock.calls[0][0]).toEqual({ name: '新名', description: '旧描述', folder_path: 'docs' });
  });

  it('名称为空保存回调不触发并显示校验错误', () => {
    const onSaveBasic = vi.fn();
    renderDlg({ onSaveBasic });
    fireEvent.change(screen.getByTestId('kb-settings-name'), { target: { value: '  ' } });
    fireEvent.click(screen.getByTestId('kb-settings-basic-save'));
    expect(onSaveBasic).not.toHaveBeenCalled();
    expect(screen.getByTestId('kb-settings-basic-error')).toBeInTheDocument();
  });

  it('分块页签：从 config_json 预填；参数变更先弹重解析确认，确认后才派发 onSetConfig', () => {
    const onSetConfig = vi.fn();
    renderDlg({ onSetConfig });
    fireEvent.click(screen.getByTestId('kb-settings-tab-chunker'));
    expect((screen.getByTestId('kb-settings-chunk-size') as HTMLInputElement).value).toBe('500');
    fireEvent.change(screen.getByTestId('kb-settings-chunk-size'), { target: { value: '600' } });
    fireEvent.click(screen.getByTestId('kb-settings-chunker-save'));
    // 先出现确认框，不直接派发
    expect(onSetConfig).not.toHaveBeenCalled();
    expect(screen.getByTestId('kb-settings-reparse-confirm-box')).toBeInTheDocument();
    fireEvent.click(screen.getByTestId('kb-settings-reparse-confirm'));
    expect(onSetConfig).toHaveBeenCalledTimes(1);
    const cfg = JSON.parse(onSetConfig.mock.calls[0][0] as string);
    expect(cfg.chunker).toEqual({ type: 'char', chunk_size: 600, chunk_overlap: 50 });
    expect(cfg.embedding.model).toBe('m1');
  });

  it('分块参数未变时保存直接派发，不弹确认', () => {
    const onSetConfig = vi.fn();
    renderDlg({ onSetConfig });
    fireEvent.click(screen.getByTestId('kb-settings-tab-chunker'));
    fireEvent.click(screen.getByTestId('kb-settings-chunker-save'));
    expect(onSetConfig).toHaveBeenCalledTimes(1);
    expect(screen.queryByTestId('kb-settings-reparse-confirm-box')).toBeNull();
  });

  it('非法分块参数（overlap >= size）显示校验错误不派发', () => {
    const onSetConfig = vi.fn();
    renderDlg({ onSetConfig });
    fireEvent.click(screen.getByTestId('kb-settings-tab-chunker'));
    fireEvent.change(screen.getByTestId('kb-settings-chunk-overlap'), { target: { value: '500' } });
    fireEvent.click(screen.getByTestId('kb-settings-chunker-save'));
    expect(onSetConfig).not.toHaveBeenCalled();
    expect(screen.getByTestId('kb-settings-chunker-error')).toBeInTheDocument();
  });

  it('生成画像按钮回调 onGenerateProfile', () => {
    const onGenerateProfile = vi.fn();
    renderDlg({ onGenerateProfile });
    fireEvent.click(screen.getByTestId('kb-settings-generate-profile'));
    expect(onGenerateProfile).toHaveBeenCalledTimes(1);
  });

  it('关闭按钮回调 onClose', () => {
    const onClose = vi.fn();
    renderDlg({ onClose });
    fireEvent.click(screen.getByTestId('kb-settings-close'));
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});
