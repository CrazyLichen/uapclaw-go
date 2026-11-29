// features/knowledge/index.tsx 知识库一级页签出口（30.7 列表页 + 30.8 知识库详情页）
import { useCallback, useEffect, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { filterKnowledgeList, searchKnowledgeList, sortKnowledgeList } from './knowledgePresentation';
import type { KBListItem, KnowledgeSortKey, KnowledgeView } from './knowledgePresentation';
import { kbAdminApi } from './api/kbAdminApi';
import { KnowledgeSidebar } from './KnowledgeSidebar';
import { KBListContent } from './KBListContent';
import type { KBStatisticsMap } from './KBListContent';
import { CreateKBWizard } from './CreateKBWizard/CreateKBWizard';
import { KBSettingsDialog } from './KBSettingsDialog';
import { KBDetailContent } from './KBDetailContent';
import './styles/knowledge.css';

// KnowledgePage 页面出口（App.tsx 消费）
export function KnowledgePage() {
  const { t } = useTranslation();
  const [kbs, setKbs] = useState<KBListItem[] | null>(null);
  const [statistics, setStatistics] = useState<KBStatisticsMap>(new Map());
  const [view, setView] = useState<KnowledgeView>('all');
  const [searchQuery, setSearchQuery] = useState('');
  const [sortKey, setSortKey] = useState<KnowledgeSortKey>('updated_at');
  const [detailKBId, setDetailKBId] = useState<string | null>(null);
  const [wizardOpen, setWizardOpen] = useState(false);
  // 30.9a：设置弹窗 / 删除确认框 / 操作错误提示
  const [settingsKBId, setSettingsKBId] = useState<string | null>(null);
  const [confirmDeleteKB, setConfirmDeleteKB] = useState<KBListItem | null>(null);
  const [settingsError, setSettingsError] = useState('');

  // 进页签拉全量列表 + 一次统计（spec §2.2）
  const reload = useCallback(async () => {
    try {
      const [list, stats] = await Promise.all([kbAdminApi.listKBs(), kbAdminApi.getStatistics()]);
      setKbs(list);
      setStatistics(new Map(stats.map(s => [s.kb_id, s])));
    } catch {
      setKbs([]);
    }
  }, []);
  useEffect(() => { void reload(); }, [reload]);

  // 置顶乐观更新：先翻转 UI，pin 失败回滚并提示（spec §2.2）
  const handleTogglePin = useCallback(async (id: string, pinned: boolean) => {
    const prev = kbs;
    setKbs(cur => (cur ?? []).map(kb => (kb.id === id ? { ...kb, pinned } : kb)));
    try {
      await kbAdminApi.pinKB(id, pinned);
    } catch {
      setKbs(prev ?? []);
      console.error(t('knowledge.pinFailed'));
    }
  }, [kbs, t]);

  // counts 侧栏计数（30.9a 不变）
  const counts = useMemo(() => ({
    all: kbs?.length ?? 0,
    pinned: (kbs ?? []).filter(kb => kb.pinned).length,
    recent: Math.min(kbs?.length ?? 0, 10),
  }), [kbs]);

  const visible = useMemo(() => {
    const filtered = filterKnowledgeList(kbs ?? [], view);
    const searched = searchKnowledgeList(filtered, searchQuery);
    return view === 'recent' ? searched : sortKnowledgeList(searched, sortKey);
  }, [kbs, view, searchQuery, sortKey]);

  // ── 30.9a：编辑/删除/设置保存/分块配置/画像 handlers ──

  // handleEditKB 打开设置弹窗
  const handleEditKB = useCallback((id: string) => setSettingsKBId(id), []);

  // handleDeleteKB 打开二次确认框（展示 KB 名称警示）
  const handleDeleteKB = useCallback((id: string) => {
    setConfirmDeleteKB((kbs ?? []).find((x) => x.id === id) ?? null);
  }, [kbs]);

  // handleDeleteKBConfirmed 确认后删除并刷新
  const handleDeleteKBConfirmed = useCallback(async () => {
    if (!confirmDeleteKB) return;
    try {
      await kbAdminApi.deleteKB(confirmDeleteKB.id);
      setConfirmDeleteKB(null);
      setSettingsError('');
      await reload();
    } catch (e) {
      setSettingsError(e instanceof Error ? e.message : String(e));
    }
  }, [confirmDeleteKB, reload]);

  // handleSaveBasic 基本信息：folder_path 变更走 move（先归类），名称/描述走 update（spec §3.1）
  const handleSaveBasic = useCallback(async (kb: KBListItem, p: { name: string; description: string; folder_path: string }) => {
    try {
      if (p.folder_path !== kb.folder_path) {
        const moved = await kbAdminApi.moveKB(kb.id, p.folder_path);
        await kbAdminApi.updateKB({ ...moved, name: p.name, description: p.description });
      } else {
        await kbAdminApi.updateKB({ ...kb, name: p.name, description: p.description });
      }
      setSettingsKBId(null);
      setSettingsError('');
      await reload();
    } catch (e) {
      setSettingsError(e instanceof Error ? e.message : String(e));
    }
  }, [reload]);

  // handleSetConfig 分块配置：全库重解析编排（进度走既有 taskEventStore 事件流）
  const handleSetConfig = useCallback(async (kb: KBListItem, configJson: string) => {
    try {
      await kbAdminApi.setKBConfig(kb.id, configJson);
      setSettingsKBId(null);
      setSettingsError('');
    } catch (e) {
      setSettingsError(e instanceof Error ? e.message : String(e));
    }
  }, []);

  // handleGenerateProfile 同步画像生成后刷新列表
  const handleGenerateProfile = useCallback(async (kb: KBListItem) => {
    try {
      await kbAdminApi.generateKBProfile(kb.id);
      setSettingsError('');
      await reload();
    } catch (e) {
      setSettingsError(e instanceof Error ? e.message : String(e));
    }
  }, [reload]);

  if (detailKBId) {
    // 知识库详情（30.8：组件级子视图切换，不引入路由）
    return (
      <div className="knowledge-detail flex flex-1 flex-col min-h-0" data-testid="knowledge-detail">
        <KBDetailContent kbId={detailKBId} onBack={() => setDetailKBId(null)} />
      </div>
    );
  }

  return (
    <div className="knowledge-page flex flex-1 min-h-0" data-testid="knowledge-page">
      <KnowledgeSidebar active={view} counts={counts} onChange={setView} />
      {kbs === null ? (
        <div className="flex-1" data-testid="kb-loading" />
      ) : (
        <KBListContent
          kbs={visible}
          statistics={statistics}
          searchQuery={searchQuery}
          sortKey={sortKey}
          onSearchChange={setSearchQuery}
          onSortChange={setSortKey}
          onOpen={setDetailKBId}
          onTogglePin={handleTogglePin}
          onEditKB={handleEditKB}
          onDeleteKB={handleDeleteKB}
          onCreate={() => setWizardOpen(true)}
        />
      )}
      <CreateKBWizard
        open={wizardOpen}
        onClose={() => setWizardOpen(false)}
        onCreated={() => { setWizardOpen(false); void reload(); }}
      />
      {/* 30.9a：KB 设置弹窗（编辑/分块配置/画像） */}
      {settingsKBId && (() => {
        const kb = (kbs ?? []).find((x) => x.id === settingsKBId);
        return kb ? (
          <KBSettingsDialog
            kb={kb}
            onClose={() => setSettingsKBId(null)}
            onSaveBasic={(p) => void handleSaveBasic(kb, p)}
            onSetConfig={(cfg) => void handleSetConfig(kb, cfg)}
            onGenerateProfile={() => void handleGenerateProfile(kb)}
          />
        ) : null;
      })()}
      {/* 30.9a：KB 删除二次确认框 */}
      {confirmDeleteKB && (
        <div className="kb-delete fixed inset-0 z-50 flex items-center justify-center bg-black/40" data-testid="kb-delete-overlay" onClick={() => setConfirmDeleteKB(null)}>
          <div className="flex w-[420px] max-w-[90vw] flex-col gap-3 rounded-lg border bg-white p-4 text-sm dark:bg-gray-900" data-testid="kb-delete-dialog" onClick={(e) => e.stopPropagation()}>
            <span data-testid="kb-delete-text">{t('knowledge.kbDeleteConfirm', { name: confirmDeleteKB.name })}</span>
            {settingsError && <span className="text-xs text-red-500" data-testid="kb-delete-error">{settingsError}</span>}
            <div className="flex gap-2">
              <button type="button" className="rounded border border-red-300 px-2 py-0.5 text-xs text-red-600" data-testid="kb-delete-confirm" onClick={() => void handleDeleteKBConfirmed()}>
                {t('knowledge.kbDelete')}
              </button>
              <button type="button" className="rounded border px-2 py-0.5 text-xs" data-testid="kb-delete-cancel" onClick={() => setConfirmDeleteKB(null)}>
                {t('knowledge.uploadCancel')}
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
