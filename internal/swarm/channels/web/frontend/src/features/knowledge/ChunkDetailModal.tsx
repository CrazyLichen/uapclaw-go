// ChunkDetailModal 分块详情弹层（31.5d 改造：检索测试命中详情用）：
// 标题「片段详情 · 文件名」替代裸 UUID；chunk_type 中文标签；正文 + 定位描述 + 操作插槽。
import type { ReactNode } from 'react';
import { useTranslation } from 'react-i18next';
import type { KBChunkItem } from './api/kbAdminApi';
import { parseLocators, describeLocators } from './locatorsPresentation';
import { chunkTypeLabel } from './chunkListPresentation';

// tChunkTypeLabel 分块类型 → 中文标签（与 ChunkListPanel 同口径，走共享 chunkTypeLabel）
function tChunkTypeLabel(v: string): string {
  return chunkTypeLabel(v);
}

// ChunkDetailModalProps 弹层入参
interface ChunkDetailModalProps {
  chunk: KBChunkItem;
  // title 弹层标题（检索命中传「片段详情 · 文件名」；缺省回退片段详情）
  title?: string;
  onClose: () => void;
  // actions 操作插槽
  actions?: ReactNode;
  // gqHit 问题增强命中徽标（检索测试命中透传；true 时正文上方显示徽标）
  gqHit?: boolean;
  // questions 本次命中的生成问题列表（gqHit 时渲染「命中问题」区）
  questions?: string[];
}

export function ChunkDetailModal({ chunk, title, onClose, actions, gqHit, questions }: ChunkDetailModalProps) {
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
          {/* 31.5d：标题从裸 UUID 改「片段详情 · 文件名」；类型中文标签 */}
          <span className="chunk-modal__title text-sm font-medium" data-testid="chunk-modal-title">
            {title ?? t('knowledge.chunkDetailTitle')}
          </span>
          <span className="chunk-modal__type rounded bg-gray-100 px-1.5 py-0.5 text-xs dark:bg-gray-800">{tChunkTypeLabel(chunk.chunk_type)}</span>
          <span className="chunk-modal__revision text-xs text-text-secondary">rev {chunk.revision}</span>
          <span className="chunk-modal__enabled text-xs text-text-secondary">
            {chunk.enabled ? t('knowledge.chunkEnabled') : t('knowledge.chunkDisabled')}
          </span>
          <button type="button" className="chunk-modal__close ml-auto rounded border px-2 py-0.5 text-xs" data-testid="chunk-modal-close" onClick={onClose}>
            {t('knowledge.close')}
          </button>
        </div>
        {/* 命中生成问题区（检索测试 gq 命中透传）：正文上方列问题列表 */}
        {gqHit && (
          <div className="chunk-modal__gq rounded border p-2 text-sm" data-testid="chunk-modal-gq">
            <span className="rounded bg-purple-100 px-1.5 py-0.5 text-xs text-purple-700 dark:bg-purple-900 dark:text-purple-300">
              {t('knowledge.hitGQ', { defaultValue: '生成问题命中' })}
            </span>
            {questions && questions.length > 0 && (
              <ul className="mt-1 list-disc pl-4 text-xs text-text-secondary">
                {questions.map((q) => (
                  <li key={q}>{q}</li>
                ))}
              </ul>
            )}
          </div>
        )}
        <div className="chunk-modal__text max-h-[50vh] overflow-y-auto whitespace-pre-wrap [overflow-wrap:anywhere] text-sm" data-testid="chunk-modal-text">
          {chunk.text}
        </div>
        {locatorText && (
          <div className="chunk-modal__locator text-xs text-text-secondary" data-testid="chunk-modal-locator">
            {t('knowledge.locatorLabel')}：{locatorText}
          </div>
        )}
        {actions && <div className="chunk-modal__actions flex flex-wrap gap-2 border-t pt-2">{actions}</div>}
      </div>
    </div>
  );
}
