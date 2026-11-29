// features/knowledge/index.tsx 知识库一级页签出口（30.7：列表页 + 详情占位）。
// T5 先落页面壳；列表页/向导由 T6/T7 填充。
import { useTranslation } from 'react-i18next';

// KnowledgePage 页面出口（App.tsx 消费）
export function KnowledgePage() {
  const { t } = useTranslation();
  return (
    <div className="app-section" data-testid="knowledge-page">
      <div className="p-4">{t('knowledge.detailBuilding')}</div>
    </div>
  );
}
