// ChunkDetailModal 分块详情弹层（30.8 spec §3.6，8a/8b 共用最终形态）：
// 正文展示 + 定位描述文字 + 操作入口插槽（8b 注入编辑/启停/删除/版本/生成问题）。
import type { ReactNode } from 'react';
import { useTranslation } from 'react-i18next';
import type { KBChunkItem } from './api/kbAdminApi';
import { parseLocators, describeLocators } from './locatorsPresentation';

// ChunkDetailModalProps 弹层入参
interface ChunkDetailModalProps {
  chunk: KBChunkItem;
  onClose: () => void;
  // actions 操作插槽（8b ChunkListPanel 注入；8a 检索面板先只用默认无）
  actions?: ReactNode;
}

export function ChunkDetailModal({ chunk, onClose, actions }: ChunkDetailModalProps) {
  const { t } = useTranslation();
  const locators = parseLocators(chunk.locators_json);
  const locatorText = describeLocators(locators);
  return (
    <div className="chunk-modal fixed inset-0 z-50 flex items-center justify-center bg-black/40" data-testid="chunk-modal-overlay" onClick={onClose}>
      <div
        className="chunk-modal__panel flex max-h-[80vh] w-[560px] max-w-[90vw] flex-col gap-3 rounded-lg border bg-white p-4 dark:bg-gray-900"
        data-testid="chunk-modal"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="chunk-modal__header flex items-center gap-2">
          <span className="chunk-modal__id text-sm font-medium">{chunk.id}</span>
          <span className="chunk-modal__type rounded bg-gray-100 px-1.5 py-0.5 text-xs dark:bg-gray-800">{chunk.chunk_type}</span>
          <span className="chunk-modal__revision text-xs opacity-60">rev {chunk.revision}</span>
          <span className="chunk-modal__enabled text-xs opacity-60">
            {chunk.enabled ? t('knowledge.chunkEnabled') : t('knowledge.chunkDisabled')}
          </span>
          <button type="button" className="chunk-modal__close ml-auto rounded border px-2 py-0.5 text-xs" data-testid="chunk-modal-close" onClick={onClose}>
            {t('knowledge.close')}
          </button>
        </div>
        <div className="chunk-modal__text max-h-[50vh] overflow-y-auto whitespace-pre-wrap text-sm" data-testid="chunk-modal-text">
          {chunk.text}
        </div>
        {locatorText && (
          <div className="chunk-modal__locator text-xs opacity-70" data-testid="chunk-modal-locator">
            {t('knowledge.locatorLabel')}：{locatorText}
          </div>
        )}
        {actions && <div className="chunk-modal__actions flex flex-wrap gap-2 border-t pt-2">{actions}</div>}
      </div>
    </div>
  );
}
