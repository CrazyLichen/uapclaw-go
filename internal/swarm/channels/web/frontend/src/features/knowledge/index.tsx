// features/knowledge/index.tsx 知识库一级页签出口（30.9c 反馈①改版：对齐专家管理
// 形态——PageHeader 标题介绍 + 顶部 Tab（全部/最近更新）+ 类型筛选 chips + 卡片网格）
import { useCallback, useEffect, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Filter } from 'lucide-react';
import { Button, Dialog, PageHeader, Tabs } from '../../components/ui';
import { filterKnowledgeByType, filterKnowledgeList, searchKnowledgeList, sortKnowledgeList } from './knowledgePresentation';
import type { KBListItem, KnowledgeSortKey, KnowledgeTypeFilter, KnowledgeView } from './knowledgePresentation';
import { kbAdminApi } from './api/kbAdminApi';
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
  // 30.9c 反馈①：库类型筛选（"全部" Tab 下的 chips）
  const [typeFilter, setTypeFilter] = useState<KnowledgeTypeFilter>('all');
  const [searchQuery, setSearchQuery] = useState('');
  const [sortKey, setSortKey] = useState<KnowledgeSortKey>('updated_at');
  // 30.10 搜索/排序弹框（右上角漏斗按钮触发，不占工具行比例）
  const [searchDialogOpen, setSearchDialogOpen] = useState(false);
  const [detailKBId, setDetailKBId] = useState<string | null>(null);
  // 创建入口：整页创建视图（对齐专家页签创建形态，非弹窗）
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

  const visible = useMemo(() => {
    const filtered = filterKnowledgeList(kbs ?? [], view);
    const byType = filterKnowledgeByType(filtered, typeFilter);
    const searched = searchKnowledgeList(byType, searchQuery);
    return view === 'recent' ? searched : sortKnowledgeList(searched, sortKey);
  }, [kbs, view, typeFilter, searchQuery, sortKey]);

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
    // 知识库详情（30.8：组件级子视图切换，不引入路由）；
    // 30.10：列表数据直接传入（标题/配置即时渲染，不再回退显示内部 id）
    const detailKB = (kbs ?? []).find((k) => k.id === detailKBId) ?? null;
    return (
      <div className="knowledge-detail flex flex-1 flex-col min-h-0" data-testid="knowledge-detail">
        <KBDetailContent kbId={detailKBId} kb={detailKB} onBack={() => setDetailKBId(null)} />
      </div>
    );
  }

  if (wizardOpen) {
    // 整页创建视图（30.10：对齐专家页签创建形态，替换原弹窗向导；page-content 同款白底）
    return (
      <div className="page-content knowledge-page" data-testid="knowledge-create">
        <CreateKBWizard
          open={wizardOpen}
          onClose={() => setWizardOpen(false)}
          onCreated={() => { setWizardOpen(false); void reload(); }}
        />
      </div>
    );
  }

  return (
    <div className="page-content knowledge-page" data-testid="knowledge-page">
      <div className="page-shell flex-none">
        <PageHeader title={t('knowledge.pageTitle')} subtitle={t('knowledge.pageSubtitle')} />
        {/* 30.10 工具行对齐专家 mine 形态：page-toolbar 两行网格——
            行1 左 Tab / 右 筛选+搜索+创建；行2 库类型筛选 chips（类似我的专家下的专家/专家团次级 Tab） */}
        <div className="page-toolbar knowledge-page-toolbar" data-testid="knowledge-page-toolbar">
          <Tabs
            role="tablist"
            ariaLabel={t('knowledge.pageTitle')}
            wrapperTestId="knowledge-primary-tabs"
            itemTestId="knowledge-primary-tab"
            className="page-tabs"
            value={view}
            onChange={(v) => setView(v as KnowledgeView)}
            items={[
              { value: 'all', label: t('knowledge.viewAll') },
              { value: 'recent', label: t('knowledge.viewRecent') },
            ]}
          />
          <div className="knowledge-toolbar-actions flex items-center gap-2" data-testid="knowledge-toolbar-actions">
            {/* 30.10 搜索/排序收进弹框：右上角漏斗图标按钮，不占工具行比例 */}
            <button
              type="button"
              className="page-card-action"
              aria-label={t('knowledge.searchDialogTitle')}
              data-tooltip={t('knowledge.searchDialogTitle')}
              data-testid="knowledge-search-trigger"
              onClick={() => setSearchDialogOpen(true)}
            >
              <Filter size={16} className="text-text-meta" />
            </button>
            <Button variant="primary" size="sm" data-testid="kb-create" onClick={() => setWizardOpen(true)}>
              {t('knowledge.createKB')}
            </Button>
          </div>
          {/* 库类型筛选 chips（仅"全部" Tab 展示，次级行） */}
          {view === 'all' && (
            <div className="knowledge-type-filter flex gap-2 text-sm" data-testid="knowledge-type-filter">
              {(['all', 'document', 'graph'] as const).map(tp => (
                <button
                  key={tp}
                  type="button"
                  className={`knowledge-type-filter__item rounded-full border px-3 py-1${typeFilter === tp ? ' knowledge-type-filter__item--active border-blue-500 text-blue-600' : ' opacity-70'}`}
                  data-testid={`knowledge-type-filter-${tp}`}
                  onClick={() => setTypeFilter(tp)}
                >
                  {tp === 'all' ? t('knowledge.viewAll') : t(tp === 'graph' ? 'knowledge.typeGraph' : 'knowledge.typeDocument')}
                </button>
              ))}
            </div>
          )}
        </div>
      </div>
      {kbs === null ? (
        <div className="flex-1" data-testid="kb-loading" />
      ) : (
        <div className="page-scroll flex-1" data-testid="kb-scroll">
          <KBListContent
            kbs={visible}
            statistics={statistics}
            onOpen={setDetailKBId}
            onTogglePin={handleTogglePin}
            onEditKB={handleEditKB}
            onDeleteKB={handleDeleteKB}
            onCreate={() => setWizardOpen(true)}
          />
        </div>
      )}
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
      {/* 30.10 搜索/排序弹框（漏斗按钮触发） */}
      <Dialog
        open={searchDialogOpen}
        titleId="knowledge-search-dialog-title"
        onCancel={() => setSearchDialogOpen(false)}
        onBackdropClick={() => setSearchDialogOpen(false)}
      >
        {searchDialogOpen && (
          <div className="flex w-[360px] flex-col gap-3 p-4" data-testid="knowledge-search-dialog">
            <h3 id="knowledge-search-dialog-title" className="text-base font-semibold text-text">
              {t('knowledge.searchDialogTitle')}
            </h3>
            <input
              className="w-full rounded-md border px-3 py-1.5 text-sm"
              data-testid="kb-search"
              autoFocus
              placeholder={t('knowledge.searchPlaceholder')}
              value={searchQuery}
              onChange={(e) => setSearchQuery(e.target.value)}
            />
            <div className="flex flex-col gap-1 text-sm">
              <span className="text-xs opacity-60">{t('knowledge.sortUpdated')}</span>
              <div className="flex flex-col">
                {([
                  { value: 'updated_at', label: t('knowledge.sortUpdated') },
                  { value: 'created_at', label: t('knowledge.sortCreated') },
                  { value: 'name', label: t('knowledge.sortName') },
                ] as const).map(opt => (
                  <label key={opt.value} className="flex items-center gap-2 py-0.5">
                    <input
                      type="radio"
                      name="kb-sort"
                      checked={sortKey === opt.value}
                      onChange={() => setSortKey(opt.value)}
                      data-testid={`kb-sort-${opt.value}`}
                    />
                    {opt.label}
                  </label>
                ))}
              </div>
            </div>
            <div className="flex justify-end">
              <Button size="sm" data-testid="knowledge-search-close" onClick={() => setSearchDialogOpen(false)}>
                {t('common.confirm')}
              </Button>
            </div>
          </div>
        )}
      </Dialog>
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
