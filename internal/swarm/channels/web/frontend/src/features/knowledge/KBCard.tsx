// KBCard 知识库卡片（名称/AI 描述/类型徽标/统计/置顶星标/编辑删除菜单；点击进详情占位）
import { useState } from 'react';
import { useTranslation } from 'react-i18next';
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
  const [menuOpen, setMenuOpen] = useState(false);
  return (
    <div className="kb-card relative rounded-xl border p-4 cursor-pointer hover:shadow-md" data-testid={`kb-card-${kb.id}`} onClick={() => onOpen(kb.id)}>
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
        <button
          type="button"
          aria-label="menu"
          className="kb-card__menu text-sm leading-none opacity-50"
          data-testid={`kb-menu-${kb.id}`}
          onClick={(e) => { e.stopPropagation(); setMenuOpen((v) => !v); }}
        >⋯</button>
        {menuOpen && (
          <div className="kb-card__dropdown absolute right-2 top-8 z-10 flex flex-col rounded border bg-white text-xs dark:bg-gray-900" data-testid={`kb-dropdown-${kb.id}`} onClick={(e) => e.stopPropagation()}>
            <button type="button" className="px-3 py-1 text-left hover:bg-gray-100 dark:hover:bg-gray-800" data-testid={`kb-edit-${kb.id}`} onClick={() => { setMenuOpen(false); onEdit(kb.id); }}>
              {t('knowledge.kbEdit')}
            </button>
            <button type="button" className="px-3 py-1 text-left text-red-600 hover:bg-gray-100 dark:hover:bg-gray-800" data-testid={`kb-delete-${kb.id}`} onClick={() => { setMenuOpen(false); onDelete(kb.id); }}>
              {t('knowledge.kbDelete')}
            </button>
          </div>
        )}
      </div>
      {kb.description && <p className="kb-card__desc mt-2 text-sm opacity-70 line-clamp-2">{kb.description}</p>}
      <div className="kb-card__stats mt-3 text-xs opacity-60">
        {docCount} {t('knowledge.docsUnit')} · {chunkCount} {t('knowledge.chunksUnit')}
      </div>
    </div>
  );
}
