// KBListContent 列表主体：卡片网格 + 空态（工具行已上移 page-toolbar，对齐专家管理页）
import { useTranslation } from 'react-i18next';
import type { KBListItem } from './knowledgePresentation';
import { KBCard } from './KBCard';

// KBStatisticsMap 逐 KB 统计（kb_id → 计数）
export type KBStatisticsMap = Map<string, { doc_count: number; chunk_count: number }>;

// KBListContentProps 列表主体入参
interface KBListContentProps {
  kbs: KBListItem[];
  statistics: KBStatisticsMap;
  onOpen: (id: string) => void;
  onTogglePin: (id: string, pinned: boolean) => void;
  // 30.9a：编辑（打开设置弹窗）/ 删除（父级二次确认）
  onEditKB: (id: string) => void;
  onDeleteKB: (id: string) => void;
}

export function KBListContent({
  kbs, statistics, onOpen, onTogglePin, onEditKB, onDeleteKB,
}: KBListContentProps) {
  const { t } = useTranslation();
  return (
    <div className="kb-list flex-1 flex flex-col min-h-0 p-4" data-testid="kb-list">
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
