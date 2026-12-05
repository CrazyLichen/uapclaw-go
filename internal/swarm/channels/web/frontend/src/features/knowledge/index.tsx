// features/knowledge/index.tsx 知识库一级页签出口（30.9c 反馈①改版：对齐专家管理
// 形态——PageHeader 标题介绍 + 顶部 Tab（全部/最近更新）+ 类型筛选 chips + 卡片网格）
import { useCallback, useEffect, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Button, PageHeader, PageToolbarSearch, Tabs } from '../../components/ui';
import { FilterDropdown } from '../../components/SkillPanel/SkillPanelWidgets';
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
  // 排序筛选下拉开合（专家同款 FilterDropdown）
  const [sortOpen, setSortOpen] = useState(false);
  const [detailKBId, setDetailKBId] = useState<string | null>(null);
  // 创建入口：整页创建视图（对齐专家页签创建形态，非弹窗）
  const [wizardOpen, setWizardOpen] = useState(false);
  // 30.9a：设置弹窗 / 操作错误提示（删除入口收敛到详情页，卡片不再提供删除）
  const [settingsKBId, setSettingsKBId] = useState<string | null>(null);
  const [settingsError, setSettingsError] = useState('');
  // 31.5m-ui：上传任务面板「查看」跳转（window 事件 → 定位库 + 文档）
  const [openDocRequest, setOpenDocRequest] = useState<{ kbId: string; docId: string } | null>(null);
  const [openDocId, setOpenDocId] = useState<string | null>(null);
  useEffect(() => {
    const onOpen = (e: Event) => {
      const d = (e as CustomEvent<{ kbId: string; docId: string }>).detail;
      if (d?.kbId && d?.docId) {
        setOpenDocRequest(d);
        setOpenDocId(d.docId);
      }
    };
    window.addEventListener('kbOpenDoc', onOpen);
    return () => window.removeEventListener('kbOpenDoc', onOpen);
  }, []);
  useEffect(() => {
    if (openDocRequest) setDetailKBId(openDocRequest.kbId);
  }, [openDocRequest]);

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

  // ── 30.9a：编辑/设置保存/分块配置/画像 handlers ──

  // handleEditKB 打开设置弹窗
  const handleEditKB = useCallback((id: string) => setSettingsKBId(id), []);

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
      // 31.5b 反馈④：加 page-content 类——与新建页同款 32px 顶部内边距，返回按钮高度对齐
      <div className="knowledge-detail page-content flex flex-1 flex-col min-h-0" data-testid="knowledge-detail">
        <KBDetailContent kbId={detailKBId} kb={detailKB} initialDocId={openDocId} onBack={() => { setDetailKBId(null); setOpenDocId(null); void reload(); }} />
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
            {/* 排序筛选：专家同款 FilterDropdown（无边框文字下拉），置于搜索框左侧 */}
            <FilterDropdown
              open={sortOpen}
              onToggle={setSortOpen}
              onClose={() => setSortOpen(false)}
              value={sortKey}
              onChange={(next) => { setSortKey(next); setSortOpen(false); }}
              options={[
                { value: 'updated_at', label: t('knowledge.sortUpdated') },
                { value: 'created_at', label: t('knowledge.sortCreated') },
                { value: 'name', label: t('knowledge.sortName') },
              ]}
              testId="kb-sort"
            />
            <PageToolbarSearch
              wrapperTestId="knowledge-search"
              inputTestId="kb-search"
              name="knowledge-search"
              autoComplete="off"
              aria-label={t('knowledge.searchPlaceholder')}
              placeholder={t('knowledge.searchPlaceholder')}
              value={searchQuery}
              onChange={(e) => setSearchQuery(e.target.value)}
              onClear={() => setSearchQuery('')}
            />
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
                  className={`knowledge-type-filter__item rounded-full border px-3 py-1${typeFilter === tp ? ' knowledge-type-filter__item--active border-blue-500 text-blue-600' : ' text-text-secondary'}`}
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
            apiError={settingsError}
          />
        ) : null;
      })()}
    </div>
  );
}
