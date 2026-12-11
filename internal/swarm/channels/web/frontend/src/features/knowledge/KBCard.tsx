// KBCard 知识库卡片（30.10 对齐专家卡片：PageCard 统一骨架 + label chips（类型/统计）+
// 悬浮图标操作（置顶）+ 胶囊文字按钮（编辑，对齐专家卡片"安装"按钮形态，复用
// connector-market-card-install 样式类）；点击进详情。
// 31.5 系统库（readonly）：置顶/编辑被后端拒绝（readonlyKBDenySet）；2026-12-11 用户拍板
// 不允许的操作直接隐藏按钮（不再置灰占位）。删除入口只在详情页（readonly 同样隐藏）
import { Star } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { PageCard } from '../../components/ui';
// 编辑胶囊按钮复用专家卡片"安装"样式类（App.tsx 静态引入 ConnectorMarket，样式已全局可用；
// 显式 import 与 ExtensionPickerPanel 先例一致，防后续改懒加载时漏样式）
import '../../components/ConnectorMarket/ConnectorMarket.css';
import { useAdaptiveTooltip } from '../../hooks/useAdaptiveTooltip';
import type { KBListItem } from './knowledgePresentation';
import { extractChunker, extractEnhance } from './kbSettingsPresentation';

// KBCardProps 卡片入参（statistics 由父级从 kb.kb.statistics 聚合传入）
interface KBCardProps {
  kb: KBListItem;
  docCount: number;
  chunkCount: number;
  onOpen: (id: string) => void;
  onTogglePin: (id: string, pinned: boolean) => void;
  // 30.9a：编辑（打开 KBSettingsDialog）
  onEdit: (id: string) => void;
}

export function KBCard({ kb, docCount, chunkCount, onOpen, onTogglePin, onEdit }: KBCardProps) {
  const { t } = useTranslation();
  const pinTip = useAdaptiveTooltip({ placement: 'top' });
  // 系统库（readonly）：置顶/编辑被后端拒绝（readonlyKBDenySet），直接隐藏按钮
  const locked = kb.readonly;
  const typeLabel = kb.type === 'graph' ? t('knowledge.typeGraph') : t('knowledge.typeDocument');
  // 增强配置回显（2026-12-10 用户拍板：卡片展示父子分块/问题生成状态）
  const chips: string[] = [];
  if (extractChunker(kb.config_json).enable_parent_child) chips.push(t('knowledge.cardParentChild'));
  if (extractEnhance(kb.config_json).enabled) chips.push(t('knowledge.cardEnhance'));
  return (
    <PageCard
      testId={`kb-card-${kb.id}`}
      interactive
      actionsHover
      onClick={() => onOpen(kb.id)}
      avatar={{ name: kb.name, testId: `kb-avatar-${kb.id}` }}
      title={kb.name}
      label={[typeLabel, ...chips, `${docCount} ${t('knowledge.docsUnit')}`, `${chunkCount} ${t('knowledge.chunksUnit')}`]}
      description={kb.description || undefined}
      actionSlot={
        // readonly（系统库）不允许的操作直接隐藏（2026-12-11 用户拍板），不保留禁用占位
        !locked && (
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
            {/* 编辑：对齐专家卡片"安装"胶囊按钮形态（悬浮浮现，同款样式类） */}
            <button
              type="button"
              className="connector-market-card-install"
              aria-label="edit"
              data-tooltip={t('knowledge.kbEdit')}
              data-testid={`kb-edit-${kb.id}`}
              onClick={(e) => { e.stopPropagation(); onEdit(kb.id); }}
            >
              {t('knowledge.kbEdit')}
            </button>
          </div>
        )
      }
    />
  );
}
