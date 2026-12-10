// KBSettingsDialog 知识库设置弹窗（30.9a spec §3.1，方案 C 双页签）：
// 「基本信息」走 kb.kb.update/kb.kb.move；「分块配置」走 kb.kb.set_config（全库重解析需确认）。
// 生成画像按钮（kb.kb.generate_profile）在基本信息页签。
// API 调用由父组件负责（弹窗只派发回调），分块页签不带试切预览（D-30-9a-2）。
import { useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import type { KBListItem, WizardChunkerConfig } from './knowledgePresentation';
import { extractChunker, buildKBConfigJSON, extractEnhance, buildKBConfigEnhanceJSON, validateBasic, validateChunker, validateEnhance, needsReparseHint, CHUNKER_STRATEGY_OPTIONS, type KBEnhanceConfig } from './kbSettingsPresentation';

// KBSettingsDialogProps 弹窗入参（父组件负责调 API 与刷新）
interface KBSettingsDialogProps {
  kb: KBListItem;
  onClose: () => void;
  // onSaveBasic 保存基本信息（folder_path 变更由父级拆分 move/update 调用）
  onSaveBasic: (p: { name: string; description: string; folder_path: string }) => void;
  // onSetConfig 保存分块配置（已过重解析确认，收全量 config_json）
  onSetConfig: (configJson: string) => void;
  onGenerateProfile: () => void;
  // 父组件 API 调用错误（保存/画像失败时父级 setSettingsError 传入展示）
  apiError?: string;
}

// TabKey 页签键
type TabKey = 'basic' | 'chunker';

export function KBSettingsDialog({ kb, onClose, onSaveBasic, onSetConfig, onGenerateProfile, apiError }: KBSettingsDialogProps) {
  const { t } = useTranslation();
  const [tab, setTab] = useState<TabKey>('basic');
  const [name, setName] = useState(kb.name);
  const [description, setDescription] = useState(kb.description);
  const [folderPath, setFolderPath] = useState(kb.folder_path);
  const [basicError, setBasicError] = useState('');
  // initialChunker 以打开时刻的 config_json 为基准判定"参数是否变更"
  const initialChunker = useMemo(() => extractChunker(kb.config_json), [kb.config_json]);
  const [chunker, setChunker] = useState<WizardChunkerConfig>(initialChunker);
  const [chunkerError, setChunkerError] = useState('');
  const [confirmReparse, setConfirmReparse] = useState(false);
  // 库级增强（2026-12-10 恢复）：问题生成开关/模型/问题数——独立保存不走
  // 重解析确认（增强是解析后处理，改配置不触发全库重建）
  const initialEnhance = useMemo(() => extractEnhance(kb.config_json), [kb.config_json]);
  const [enhance, setEnhance] = useState<KBEnhanceConfig>(initialEnhance);
  const [enhanceError, setEnhanceError] = useState('');

  // saveBasic 保存基本信息（校验失败显示错误不派发）
  const saveBasic = () => {
    const err = validateBasic({ name, folder_path: folderPath });
    setBasicError(err);
    if (!err) onSaveBasic({ name: name.trim(), description, folder_path: folderPath });
  };

  // saveChunker 保存分块配置（参数变更先弹全库重解析确认框）
  const saveChunker = () => {
    const err = validateChunker(chunker);
    setChunkerError(err);
    if (err) return;
    if (needsReparseHint(initialChunker, chunker)) { setConfirmReparse(true); return; }
    onSetConfig(buildKBConfigJSON(kb.config_json, chunker));
  };

  // saveEnhance 保存增强配置（独立派发，无重解析确认）
  const saveEnhance = () => {
    const err = validateEnhance(enhance);
    setEnhanceError(err);
    if (err) return;
    onSetConfig(buildKBConfigEnhanceJSON(kb.config_json, enhance));
  };

  // confirmReparseAndSubmit 确认后派发
  const confirmReparseAndSubmit = () => {
    setConfirmReparse(false);
    onSetConfig(buildKBConfigJSON(kb.config_json, chunker));
  };

  return (
    <div className="kb-settings fixed inset-0 z-50 flex items-center justify-center bg-black/40" data-testid="kb-settings-overlay" onClick={onClose}>
      <div
        className="kb-settings__panel flex max-h-[80vh] w-[560px] max-w-[90vw] flex-col gap-3 rounded-lg border bg-white p-4 dark:bg-gray-900"
        data-testid="kb-settings"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="kb-settings__header flex items-center gap-2">
          <span className="text-sm font-medium">{t('knowledge.settingsTitle')}</span>
          <button type="button" className={`rounded px-2 py-0.5 text-xs ${tab === 'basic' ? 'bg-blue-500 text-white' : 'border'}`} data-testid="kb-settings-tab-basic" onClick={() => setTab('basic')}>
            {t('knowledge.settingsTabBasic')}
          </button>
          <button type="button" className={`rounded px-2 py-0.5 text-xs ${tab === 'chunker' ? 'bg-blue-500 text-white' : 'border'}`} data-testid="kb-settings-tab-chunker" onClick={() => setTab('chunker')}>
            {t('knowledge.settingsTabChunker')}
          </button>
          <button type="button" className="kb-settings__close ml-auto rounded border px-2 py-0.5 text-xs" data-testid="kb-settings-close" onClick={onClose}>
            {t('knowledge.close')}
          </button>
        </div>

        {tab === 'basic' && (
          <div className="kb-settings__basic flex flex-col gap-2 text-sm" data-testid="kb-settings-basic">
            <label className="flex flex-col gap-1">
              <span className="text-xs text-text-secondary">{t('knowledge.kbName')}</span>
              <input className="rounded border px-2 py-1" data-testid="kb-settings-name" value={name} onChange={(e) => setName(e.target.value)} />
            </label>
            <label className="flex flex-col gap-1">
              <span className="text-xs text-text-secondary">{t('knowledge.kbDescription')}</span>
              <textarea className="h-20 rounded border p-2" data-testid="kb-settings-description" value={description} onChange={(e) => setDescription(e.target.value)} />
            </label>
            <label className="flex flex-col gap-1">
              <span className="text-xs text-text-secondary">{t('knowledge.kbFolder')}</span>
              <input className="rounded border px-2 py-1" data-testid="kb-settings-folder" value={folderPath} onChange={(e) => setFolderPath(e.target.value)} />
            </label>
            {basicError && <span className="text-xs text-red-500" data-testid="kb-settings-basic-error">{t(`knowledge.settingsError.${basicError}`, basicError)}</span>}
            {apiError && <span className="text-xs text-red-500" data-testid="kb-settings-api-error">{apiError}</span>}
            <div className="flex gap-2">
              <button type="button" className="rounded border px-2 py-0.5 text-xs" data-testid="kb-settings-basic-save" onClick={saveBasic}>
                {t('knowledge.save')}
              </button>
              <button type="button" className="rounded border px-2 py-0.5 text-xs" data-testid="kb-settings-generate-profile" onClick={onGenerateProfile}>
                {t('knowledge.generateProfile')}
              </button>
            </div>
          </div>
        )}

        {tab === 'chunker' && (
          <div className="kb-settings__chunker flex flex-col gap-2 text-sm" data-testid="kb-settings-chunker">
            <label className="flex flex-col gap-1">
              <span className="text-xs text-text-secondary">{t('knowledge.chunkerType')}</span>
              <select className="rounded border px-2 py-1" data-testid="kb-settings-chunk-type" value={chunker.type} onChange={(e) => setChunker({ ...chunker, type: e.target.value })}>
                {/* 策略全量放行（后端 WeknoraStrategy 合法集）；中文标签见 chunkerStrategy* i18n */}
                {CHUNKER_STRATEGY_OPTIONS.map((s) => (
                  <option key={s} value={s}>{t(`knowledge.chunkerStrategy.${s}`, s)}</option>
                ))}
              </select>
              <span className="text-xs text-text-secondary">{t(`knowledge.chunkerStrategyHint.${chunker.type}`, '')}</span>
            </label>
            {/* 31.5c 反馈②：块大小/块重叠不再在库配置暴露（默认 512/80，文档级编辑时展示） */}
            {/* 31.5w：父子分块开关 + 父块大小（child=chunk_size，对齐 WeKnora chunking） */}
            <label className="flex items-center gap-2" data-testid="kb-settings-parent-child">
              <input type="checkbox" checked={chunker.enable_parent_child === true}
                onChange={(e) => setChunker({ ...chunker, enable_parent_child: e.target.checked })} />
              <span className="text-xs text-text-secondary">{t('knowledge.parentChildToggle')}</span>
            </label>
            {chunker.enable_parent_child && (
              <label className="flex flex-col gap-1">
                <span className="text-xs text-text-secondary">{t('knowledge.parentChunkSize')}</span>
                <input type="number" min={1} className="rounded border px-2 py-1"
                  data-testid="kb-settings-parent-size"
                  value={chunker.parent_chunk_size ?? 4096}
                  onChange={(e) => setChunker({ ...chunker, parent_chunk_size: Number(e.target.value) })} />
              </label>
            )}
            {chunkerError && <span className="text-xs text-red-500" data-testid="kb-settings-chunker-error">{t(`knowledge.settingsError.${chunkerError}`, chunkerError)}</span>}
            <button type="button" className="self-start rounded border px-2 py-0.5 text-xs" data-testid="kb-settings-chunker-save" onClick={saveChunker}>
              {t('knowledge.save')}
            </button>
            {/* 库级 AI 增强（问题生成）——2026-12-10 恢复库级配置；独立保存 */}
            <div className="mt-2 flex flex-col gap-2 border-t pt-2" data-testid="kb-settings-enhance">
              <span className="text-xs font-medium">{t('knowledge.enhanceSection')}</span>
              <label className="flex items-center gap-2">
                <input type="checkbox" data-testid="kb-settings-enhance-enabled"
                  checked={enhance.enabled}
                  onChange={(e) => setEnhance({ ...enhance, enabled: e.target.checked })} />
                <span className="text-xs text-text-secondary">{t('knowledge.enhanceToggle')}</span>
              </label>
              {enhance.enabled && (
                <>
                  <label className="flex flex-col gap-1">
                    <span className="text-xs text-text-secondary">{t('knowledge.enhanceModel')}</span>
                    <input className="rounded border px-2 py-1" data-testid="kb-settings-enhance-model"
                      value={enhance.model}
                      onChange={(e) => setEnhance({ ...enhance, model: e.target.value })} />
                  </label>
                  <label className="flex flex-col gap-1">
                    <span className="text-xs text-text-secondary">{t('knowledge.enhanceQuestionCount')}</span>
                    <input type="number" min={1} max={10} className="rounded border px-2 py-1" data-testid="kb-settings-enhance-count"
                      value={enhance.question_count}
                      onChange={(e) => setEnhance({ ...enhance, question_count: Number(e.target.value) })} />
                  </label>
                </>
              )}
              {enhanceError && <span className="text-xs text-red-500" data-testid="kb-settings-enhance-error">{t(`knowledge.settingsError.${enhanceError}`, enhanceError)}</span>}
              <button type="button" className="self-start rounded border px-2 py-0.5 text-xs" data-testid="kb-settings-enhance-save" onClick={saveEnhance}>
                {t('knowledge.save')}
              </button>
            </div>
          </div>
        )}

        {confirmReparse && (
          <div className="kb-settings__confirm flex flex-col gap-2 rounded border bg-orange-50 p-3 text-xs dark:bg-orange-950" data-testid="kb-settings-reparse-confirm-box">
            <span>{t('knowledge.reparseWarning')}</span>
            <div className="flex gap-2">
              <button type="button" className="rounded border border-red-300 px-2 py-0.5 text-red-600" data-testid="kb-settings-reparse-confirm" onClick={confirmReparseAndSubmit}>
                {t('knowledge.reparseConfirm')}
              </button>
              <button type="button" className="rounded border px-2 py-0.5" data-testid="kb-settings-reparse-cancel" onClick={() => setConfirmReparse(false)}>
                {t('knowledge.uploadCancel')}
              </button>
            </div>
          </div>
        )}
      </div>
    </div>
  );
}
