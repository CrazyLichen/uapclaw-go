// KBCard 知识库卡片（30.10 对齐专家卡片：PageCard 统一骨架 + label chips（类型/统计）+
// 悬浮图标操作（置顶/编辑/删除，hover 浮现 + tooltip）；点击进详情）
import { Star, SquarePen, Trash2 } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { PageCard } from '../../components/ui';
import { useAdaptiveTooltip } from '../../hooks/useAdaptiveTooltip';
import type { KBListItem } from './knowledgePresentation';

// KBCardProps 卡片入参（statistics 由父级从 kb.kb.statistics 聚合传入）
interface KBCardProps {
  kb: KBListItem;
  docCount: number;
  chunkCount: number;
  onOpen: (id: string) => void;
  onTogglePin: (id: string, pinned: boolean) => void;
  // 30.9a：编辑（打开 KBSettingsDialog）/ 删除（父级二次确认后 kb.kb.delete）
  onEdit: (id: string) => void;
  onDelete: (id: string) => void;
}

export function KBCard({ kb, docCount, chunkCount, onOpen, onTogglePin, onEdit, onDelete }: KBCardProps) {
  const { t } = useTranslation();
  const pinTip = useAdaptiveTooltip({ placement: 'top' });
  const editTip = useAdaptiveTooltip({ placement: 'top' });
  const deleteTip = useAdaptiveTooltip({ placement: 'top' });
  const typeLabel = kb.type === 'graph' ? t('knowledge.typeGraph') : t('knowledge.typeDocument');
  return (
    <PageCard
      testId={`kb-card-${kb.id}`}
      interactive
      actionsHover
      onClick={() => onOpen(kb.id)}
      avatar={{ name: kb.name, testId: `kb-avatar-${kb.id}` }}
      title={kb.name}
      label={[typeLabel, `${docCount} ${t('knowledge.docsUnit')}`, `${chunkCount} ${t('knowledge.chunksUnit')}`]}
      description={kb.description || undefined}
      actionSlot={
        <div className="flex items-center gap-1 page-card-actions-hover" data-testid={`kb-actions-${kb.id}`}>
          <button
            type="button"
            className="page-card-action"
            aria-label={kb.pinned ? 'unpin' : 'pin'}
            data-tooltip={kb.pinned ? t('knowledge.unpin') : t('knowledge.pin')}
            data-testid={`kb-pin-${kb.id}`}
            onClick={(e) => { e.stopPropagation(); onTogglePin(kb.id, !kb.pinned); }}
            {...pinTip.handlers}
          >
            <Star size={16} className={kb.pinned ? 'text-yellow-500' : 'text-text-meta'} />
          </button>
          <button
            type="button"
            className="page-card-action"
            aria-label="edit"
            data-tooltip={t('knowledge.kbEdit')}
            data-testid={`kb-edit-${kb.id}`}
            onClick={(e) => { e.stopPropagation(); onEdit(kb.id); }}
            {...editTip.handlers}
          >
            <SquarePen size={16} className="text-text-meta" />
          </button>
          <button
            type="button"
            className="page-card-action"
            aria-label="delete"
            data-tooltip={t('knowledge.kbDelete')}
            data-testid={`kb-delete-${kb.id}`}
            onClick={(e) => { e.stopPropagation(); onDelete(kb.id); }}
            {...deleteTip.handlers}
          >
            <Trash2 size={16} className="text-text-meta" />
          </button>
        </div>
      }
    />
  );
}
