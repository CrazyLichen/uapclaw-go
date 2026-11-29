// KBCard 知识库卡片（名称/AI 描述/类型徽标/统计/置顶星标；点击进详情占位）
import { useTranslation } from 'react-i18next';
import type { KBListItem } from './knowledgePresentation';

// KBCardProps 卡片入参（statistics 由父级从 kb.kb.statistics 聚合传入）
interface KBCardProps {
  kb: KBListItem;
  docCount: number;
  chunkCount: number;
  onOpen: (id: string) => void;
  onTogglePin: (id: string, pinned: boolean) => void;
}

export function KBCard({ kb, docCount, chunkCount, onOpen, onTogglePin }: KBCardProps) {
  const { t } = useTranslation();
  return (
    <div className="kb-card rounded-xl border p-4 cursor-pointer hover:shadow-md" data-testid={`kb-card-${kb.id}`} onClick={() => onOpen(kb.id)}>
      <div className="kb-card__header flex items-center gap-2">
        <span className="kb-card__type rounded px-1.5 py-0.5 text-xs opacity-70" data-testid={`kb-type-${kb.id}`}>
          {kb.type === 'graph' ? t('knowledge.typeGraph') : t('knowledge.typeDocument')}
        </span>
        <span className="kb-card__name font-medium flex-1 truncate">{kb.name}</span>
        <button
          type="button"
          aria-label={kb.pinned ? 'unpin' : 'pin'}
          className={`kb-card__pin text-lg leading-none${kb.pinned ? ' text-yellow-500' : ' opacity-30'}`}
          data-testid={`kb-pin-${kb.id}`}
          onClick={(e) => { e.stopPropagation(); onTogglePin(kb.id, !kb.pinned); }}
        >★</button>
      </div>
      {kb.description && <p className="kb-card__desc mt-2 text-sm opacity-70 line-clamp-2">{kb.description}</p>}
      <div className="kb-card__stats mt-3 text-xs opacity-60">
        {docCount} {t('knowledge.docsUnit')} · {chunkCount} {t('knowledge.chunksUnit')}
      </div>
    </div>
  );
}
