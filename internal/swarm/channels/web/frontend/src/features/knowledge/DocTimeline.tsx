// DocTimeline 文档条目内联解析时间线（30.8 spec §3.3：stages + 耗时）
import { useTranslation } from 'react-i18next';
import { parseStages, stageElapsed } from './docListPresentation';
import type { KBDocItem } from './api/kbAdminApi';

// DocTimelineProps 时间线入参
interface DocTimelineProps {
  doc: KBDocItem;
}

export function DocTimeline({ doc }: DocTimelineProps) {
  const { t } = useTranslation();
  const stages = parseStages(doc.stages_json);
  if (stages.length === 0) return null;
  return (
    <div className="doc-timeline mt-1 flex flex-col gap-0.5 text-xs opacity-80" data-testid={`doc-timeline-${doc.id}`}>
      {stages.map((s) => (
        <div key={s.stage} className="doc-timeline__stage flex items-center gap-2">
          <span className="doc-timeline__name">{t(`knowledge.stage.${s.stage}`, s.stage)}</span>
          <span className="doc-timeline__elapsed text-text-secondary">
            {stageElapsed(s) > 0 ? `${(stageElapsed(s) / 1000).toFixed(1)}s` : t('knowledge.stageRunning')}
          </span>
          {s.error && <span className="doc-timeline__error text-red-500" data-testid={`doc-timeline-error-${doc.id}`}>{s.error}</span>}
        </div>
      ))}
    </div>
  );
}
