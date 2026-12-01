// KBListContent 列表主体：卡片网格 + 空态（工具行已上移 page-toolbar；网格/空态对齐专家管理页）
import { useTranslation } from 'react-i18next';
import { EmptyState } from '../../components/ui';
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
  // 30.10：空态「新建知识库」直达按钮（对齐专家空态创建入口）
  onCreate: () => void;
}

export function KBListContent({
  kbs, statistics, onOpen, onTogglePin, onEditKB, onDeleteKB, onCreate,
}: KBListContentProps) {
  const { t } = useTranslation();
  return (
    <div className="kb-list flex-1 flex flex-col min-h-0" data-testid="kb-list">
      {kbs.length === 0 ? (
        <EmptyState id="kb-empty" text={t('knowledge.emptyCreate')}>
          <button
            type="button"
            className="h-[28px] w-[96px] rounded-full border border-[var(--color-button-border)] bg-card text-[12px] text-text"
            data-testid="kb-create-empty"
            onClick={onCreate}
          >
            {t('knowledge.createKB')}
          </button>
        </EmptyState>
      ) : (
        <div className="card-grid-auto flex-1 overflow-y-auto px-4 pb-4" data-testid="kb-list-grid">
          {/* 30.10 卡片大小对齐专家：card-grid-auto（minmax(360px,1fr) + 16px gap，index.css 全站统一） */}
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
