// features/knowledge/index.tsx 知识库一级页签出口（30.7：列表页 + 详情占位；详情真实内容 ⤵️30.8）
import { useCallback, useEffect, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { filterKnowledgeList, searchKnowledgeList, sortKnowledgeList } from './knowledgePresentation';
import type { KBListItem, KnowledgeSortKey, KnowledgeView } from './knowledgePresentation';
import { kbAdminApi } from './api/kbAdminApi';
import { KnowledgeSidebar } from './KnowledgeSidebar';
import { KBListContent } from './KBListContent';
import type { KBStatisticsMap } from './KBListContent';
import { CreateKBWizard } from './CreateKBWizard/CreateKBWizard';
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

  if (detailKBId) {
    // 详情占位（30.7 拍板：路由不引入，组件级子视图切换；真实内容 ⤵️30.8）
    return (
      <div className="knowledge-detail flex flex-1 flex-col min-h-0" data-testid="knowledge-detail">
        <button type="button" className="m-3 self-start rounded-md border px-3 py-1.5 text-sm" data-testid="kb-back" onClick={() => setDetailKBId(null)}>
          ← {t('knowledge.backToList')}
        </button>
        <div className="flex flex-1 items-center justify-center opacity-60" data-testid="kb-detail-placeholder">
          {t('knowledge.detailBuilding')}
        </div>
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
          onCreate={() => setWizardOpen(true)}
        />
      )}
      <CreateKBWizard
        open={wizardOpen}
        onClose={() => setWizardOpen(false)}
        onCreated={() => { setWizardOpen(false); void reload(); }}
      />
    </div>
  );
}
