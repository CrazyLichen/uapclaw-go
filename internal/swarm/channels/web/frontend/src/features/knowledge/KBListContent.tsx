// KBListContent 列表主体：搜索框 + 排序控件 + 卡片网格 + 新建入口
import { useTranslation } from 'react-i18next';
import type { KBListItem, KnowledgeSortKey } from './knowledgePresentation';
import { KBCard } from './KBCard';

// KBStatisticsMap 逐 KB 统计（kb_id → 计数）
export type KBStatisticsMap = Map<string, { doc_count: number; chunk_count: number }>;

// KBListContentProps 列表主体入参
interface KBListContentProps {
  kbs: KBListItem[];
  statistics: KBStatisticsMap;
  searchQuery: string;
  sortKey: KnowledgeSortKey;
  onSearchChange: (q: string) => void;
  onSortChange: (key: KnowledgeSortKey) => void;
  onOpen: (id: string) => void;
  onTogglePin: (id: string, pinned: boolean) => void;
  // 30.9a：编辑（打开设置弹窗）/ 删除（父级二次确认）
  onEditKB: (id: string) => void;
  onDeleteKB: (id: string) => void;
  onCreate: () => void;
}

export function KBListContent({
  kbs, statistics, searchQuery, sortKey, onSearchChange, onSortChange, onOpen, onTogglePin, onEditKB, onDeleteKB, onCreate,
}: KBListContentProps) {
  const { t } = useTranslation();
  return (
    <div className="kb-list flex-1 flex flex-col min-h-0 p-4" data-testid="kb-list">
      <div className="kb-list__toolbar flex items-center gap-2">
        <input
          className="kb-list__search flex-1 rounded-md border px-3 py-1.5 text-sm"
          data-testid="kb-search"
          placeholder={t('knowledge.searchPlaceholder')}
          value={searchQuery}
          onChange={(e) => onSearchChange(e.target.value)}
        />
        <select
          className="kb-list__sort rounded-md border px-2 py-1.5 text-sm"
          data-testid="kb-sort"
          value={sortKey}
          onChange={(e) => onSortChange(e.target.value as KnowledgeSortKey)}
        >
          <option value="updated_at">{t('knowledge.sortUpdated')}</option>
          <option value="created_at">{t('knowledge.sortCreated')}</option>
          <option value="name">{t('knowledge.sortName')}</option>
        </select>
        <button type="button" className="kb-list__create rounded-md border px-3 py-1.5 text-sm" data-testid="kb-create" onClick={onCreate}>
          {t('knowledge.createKB')}
        </button>
      </div>
      {kbs.length === 0 ? (
        <div className="kb-list__empty flex flex-1 flex-col items-center justify-center gap-2" data-testid="kb-empty">
          <p className="text-base opacity-70">{t('knowledge.empty')}</p>
          <p className="text-sm opacity-50">{t('knowledge.emptyCreate')}</p>
        </div>
      ) : (
        <div className="kb-list__grid mt-4 grid grid-cols-[repeat(auto-fill,minmax(240px,1fr))] gap-3 overflow-y-auto">
          {kbs.map(kb => {
            const st = statistics.get(kb.id);
            return (
              <KBCard
                key={kb.id}
                kb={kb}
                docCount={st?.doc_count ?? 0}
                chunkCount={st?.chunk_count ?? 0}
                onOpen={onOpen}
                onTogglePin={onTogglePin}
                onEdit={onEditKB}
                onDelete={onDeleteKB}
              />
            );
          })}
        </div>
      )}
    </div>
  );
}
