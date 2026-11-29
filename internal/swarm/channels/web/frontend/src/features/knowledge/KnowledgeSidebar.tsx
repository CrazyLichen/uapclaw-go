// KnowledgeSidebar 列表页左侧过滤视图（全部/置顶收藏/最近更新，对齐 WeKnora 空间侧栏形态）
import { useTranslation } from 'react-i18next';
import type { KnowledgeView } from './knowledgePresentation';

const VIEWS: { key: KnowledgeView; labelKey: string }[] = [
  { key: 'all', labelKey: 'knowledge.viewAll' },
  { key: 'pinned', labelKey: 'knowledge.viewPinned' },
  { key: 'recent', labelKey: 'knowledge.viewRecent' },
];

// KnowledgeSidebarProps 视图切换入参
interface KnowledgeSidebarProps {
  active: KnowledgeView;
  counts: Record<KnowledgeView, number>;
  onChange: (view: KnowledgeView) => void;
}

export function KnowledgeSidebar({ active, counts, onChange }: KnowledgeSidebarProps) {
  const { t } = useTranslation();
  return (
    <aside className="knowledge-sidebar flex flex-col gap-1 p-2 w-48 border-r" data-testid="knowledge-sidebar">
      {VIEWS.map(v => (
        <button
          key={v.key}
          type="button"
          className={`knowledge-sidebar__item text-left px-3 py-1.5 rounded-md text-sm${active === v.key ? ' knowledge-sidebar__item--active' : ''}`}
          data-testid={`knowledge-view-${v.key}`}
          onClick={() => onChange(v.key)}
        >
          {t(v.labelKey)}
          <span className="knowledge-sidebar__count ml-1.5 text-xs opacity-60">{counts[v.key]}</span>
        </button>
      ))}
    </aside>
  );
}
