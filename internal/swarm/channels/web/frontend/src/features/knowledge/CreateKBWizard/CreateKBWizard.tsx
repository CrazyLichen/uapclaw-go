// CreateKBWizard 三步创建向导（30.7 拍板：①名称+类型 ②embedding+chunker+试切预览 ③检索参数+生成问题开关；
// MultiKB 不做创建实体——类型只有 document/graph）
import { useCallback, useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { buildKBConfigJSON, validateWizardStep } from '../knowledgePresentation';
import type {
  WizardChunkerConfig, WizardEmbeddingConfig, WizardEnhanceConfig, WizardRerankConfig, WizardRetrievalConfig,
} from '../knowledgePresentation';
import { kbAdminApi } from '../api/kbAdminApi';

// 试切预览默认示例文本（循环 4 次凑出多块切分效果）
const SAMPLE_TEXT = '知识库用于组织相关资料，并统一配置分块、向量模型与检索索引。文件、网页等内容作为知识条目管理，入库后按配置解析和建立索引。不同知识库可以使用独立的处理配置。提问时可限定检索范围。'.repeat(4);

// DEFAULT_EMBEDDING embedding 默认表单（provider/model 由用户填，回填默认值只是骨架）
const DEFAULT_EMBEDDING: WizardEmbeddingConfig = { provider: 'openai', model_name: '', base_url: '', api_key: '' };
const DEFAULT_CHUNKER: WizardChunkerConfig = { type: 'char', chunk_size: 500, chunk_overlap: 50 };
const DEFAULT_RETRIEVAL: WizardRetrievalConfig = { top_k: 5, score_threshold: null, index_type: 'vector', use_generated_questions: true };
const DEFAULT_ENHANCE: WizardEnhanceConfig = { model: '', question_count: 3, enabled: true };
// DEFAULT_RERANK rerank 表单（31.5a：打开向导时回显 kb.global.defaults，留空=跟随全局）
const DEFAULT_RERANK: WizardRerankConfig = { api_key: '', base_url: '', model: '' };

// CreateKBWizardProps 向导入参
interface CreateKBWizardProps {
  open: boolean;
  onClose: () => void;
  onCreated: () => void;
}

export function CreateKBWizard({ open, onClose, onCreated }: CreateKBWizardProps) {
  const { t } = useTranslation();
  const [step, setStep] = useState<1 | 2 | 3>(1);
  const [name, setName] = useState('');
  const [kbType, setKbType] = useState<'document' | 'graph'>('document');
  const [embedding, setEmbedding] = useState(DEFAULT_EMBEDDING);
  const [chunker, setChunker] = useState(DEFAULT_CHUNKER);
  const [retrieval, setRetrieval] = useState(DEFAULT_RETRIEVAL);
  const [enhance, setEnhance] = useState(DEFAULT_ENHANCE);
  const [rerank, setRerank] = useState(DEFAULT_RERANK);
  const [errors, setErrors] = useState<string[]>([]);
  const [submitting, setSubmitting] = useState(false);
  // 试切预览：默认示例文本可替换；参数变更 debounce 500ms 调 kb.chunker.preview（spec §2.3）
  const [previewText, setPreviewText] = useState(SAMPLE_TEXT);
  const [previewChunks, setPreviewChunks] = useState<{ id: string; text: string }[]>([]);
  const debounceRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(() => {
    if (!open) { setStep(1); setName(''); setErrors([]); setPreviewText(SAMPLE_TEXT); setPreviewChunks([]); }
  }, [open]);

  // 31.5a：向导打开时拉取全局 embed/rerank 默认回显（embedding 仅回填空字段，用户改过不覆盖）
  useEffect(() => {
    if (!open) return;
    kbAdminApi.getGlobalDefaults().then((d) => {
      setEmbedding((prev) => ({
        ...prev,
        model_name: prev.model_name || d.embed.model,
        base_url: prev.base_url || d.embed.base_url,
        api_key: prev.api_key || d.embed.api_key,
      }));
      setRerank({
        api_key: d.rerank.api_key, base_url: d.rerank.base_url, model: d.rerank.model,
      });
    }).catch(() => { /* 全局默认拉取失败 → 保持空表单（跟随全局语义不变） */ });
  }, [open]);

  useEffect(() => {
    if (!open) return;
    if (debounceRef.current) clearTimeout(debounceRef.current);
    if (chunker.chunk_size <= 0) { setPreviewChunks([]); return; }
    debounceRef.current = setTimeout(() => {
      void kbAdminApi.previewChunks(previewText, chunker).then(setPreviewChunks).catch(() => setPreviewChunks([]));
    }, 500);
    return () => { if (debounceRef.current) clearTimeout(debounceRef.current); };
  }, [open, previewText, chunker]);

  const next = useCallback(() => {
    const errs = validateWizardStep(step, { name, kb_type: kbType, chunker, retrieval: { top_k: retrieval.top_k } });
    if (errs.length > 0) { setErrors(errs); return; }
    setErrors([]);
    setStep(s => (s === 3 ? 3 : (s + 1) as 2 | 3));
  }, [step, name, kbType, chunker, retrieval]);

  const submit = useCallback(async () => {
    setSubmitting(true);
    try {
      const configJson = buildKBConfigJSON({ embedding, chunker, retrieval, enhance, rerank });
      await kbAdminApi.createKB({ id: '', name: name.trim(), kbType, configJson, folderPath: '' });
      onCreated();
      onClose();
    } catch {
      setErrors(['create_failed']);
    } finally {
      setSubmitting(false);
    }
  }, [name, kbType, embedding, chunker, retrieval, enhance, rerank, onCreated, onClose]);

  if (!open) return null;
  return (
    <div className="kb-wizard fixed inset-0 z-50 flex items-center justify-center bg-black/40" data-testid="kb-wizard" onClick={onClose}>
      <div className="kb-wizard__panel flex max-h-[85vh] w-[720px] flex-col rounded-xl bg-white p-6 dark:bg-neutral-900" onClick={(e) => e.stopPropagation()}>
        <h2 className="kb-wizard__title text-lg font-medium">{t('knowledge.wizard.title')}</h2>
        <div className="kb-wizard__steps mt-2 flex gap-2 text-sm opacity-70" data-testid="kb-wizard-steps">
          {[1, 2, 3].map(s => (
            <span key={s} className={s === step ? 'font-medium opacity-100' : ''}>{`${s}. ${t(`knowledge.wizard.step${s}`)}`}</span>
          ))}
        </div>
        <div className="kb-wizard__body mt-4 flex-1 overflow-y-auto" data-testid={`kb-wizard-step-${step}`}>
          {step === 1 && (
            <div className="flex flex-col gap-3">
              <label className="flex flex-col gap-1 text-sm">
                {t('knowledge.wizard.nameLabel')}
                <input className="rounded-md border px-3 py-1.5" data-testid="kb-wizard-name" value={name} onChange={(e) => setName(e.target.value)} />
              </label>
              <div className="flex flex-col gap-1 text-sm">
                {t('knowledge.wizard.typeLabel')}
                <div className="flex gap-2">
                  {(['document', 'graph'] as const).map(tp => (
                    <button key={tp} type="button"
                      className={`rounded-md border px-3 py-1.5${kbType === tp ? ' border-blue-500 text-blue-600' : ''}`}
                      data-testid={`kb-wizard-type-${tp}`}
                      onClick={() => setKbType(tp)}>
                      {t(tp === 'graph' ? 'knowledge.typeGraph' : 'knowledge.typeDocument')}
                    </button>
                  ))}
                </div>
              </div>
            </div>
          )}
          {step === 2 && (
            <div className="flex gap-4">
              <div className="flex w-1/2 flex-col gap-3 text-sm">
                <input className="rounded-md border px-3 py-1.5" data-testid="kb-wizard-emb-model" placeholder={t('knowledge.wizard.embeddingModel')}
                  value={embedding.model_name} onChange={(e) => setEmbedding({ ...embedding, model_name: e.target.value })} />
                <input className="rounded-md border px-3 py-1.5" data-testid="kb-wizard-emb-url" placeholder={t('knowledge.wizard.embeddingBaseUrl')}
                  value={embedding.base_url} onChange={(e) => setEmbedding({ ...embedding, base_url: e.target.value })} />
                <input className="rounded-md border px-3 py-1.5" type="password" data-testid="kb-wizard-emb-key" placeholder={t('knowledge.wizard.embeddingApiKey')}
                  value={embedding.api_key} onChange={(e) => setEmbedding({ ...embedding, api_key: e.target.value })} />
                <input className="rounded-md border px-3 py-1.5" data-testid="kb-wizard-chunk-size" placeholder={t('knowledge.wizard.chunkSize')} type="number"
                  value={chunker.chunk_size} onChange={(e) => setChunker({ ...chunker, chunk_size: Number(e.target.value) })} />
                <input className="rounded-md border px-3 py-1.5" data-testid="kb-wizard-chunk-overlap" placeholder={t('knowledge.wizard.chunkOverlap')} type="number"
                  value={chunker.chunk_overlap} onChange={(e) => setChunker({ ...chunker, chunk_overlap: Number(e.target.value) })} />
              </div>
              <div className="kb-wizard__preview flex w-1/2 flex-col border rounded-md p-3" data-testid="kb-wizard-preview">
                <div className="flex items-center justify-between text-sm">
                  <span>{t('knowledge.wizard.previewTitle')}</span>
                  <button type="button" className="text-xs opacity-60" data-testid="kb-wizard-preview-reset" onClick={() => setPreviewText(SAMPLE_TEXT)}>
                    {t('knowledge.wizard.previewReset')}
                  </button>
                </div>
                <textarea className="mt-2 h-24 rounded border p-2 text-xs" data-testid="kb-wizard-preview-text"
                  value={previewText} onChange={(e) => setPreviewText(e.target.value)} placeholder={t('knowledge.wizard.previewPlaceholder')} />
                <ul className="mt-2 flex-1 overflow-y-auto text-xs" data-testid="kb-wizard-preview-chunks">
                  {previewChunks.map(c => (
                    <li key={c.id} className="mb-1 rounded bg-neutral-100 p-1.5 dark:bg-neutral-800">{c.text}</li>
                  ))}
                </ul>
              </div>
            </div>
          )}
          {step === 3 && (
            <div className="flex flex-col gap-3 text-sm">
              <label className="flex flex-col gap-1">
                {t('knowledge.wizard.topK')}
                <input className="rounded-md border px-3 py-1.5" data-testid="kb-wizard-topk" type="number"
                  value={retrieval.top_k} onChange={(e) => setRetrieval({ ...retrieval, top_k: Number(e.target.value) })} />
              </label>
              <label className="flex flex-col gap-1">
                {t('knowledge.wizard.scoreThreshold')}
                <input className="rounded-md border px-3 py-1.5" data-testid="kb-wizard-threshold" type="number" step="0.1"
                  value={retrieval.score_threshold ?? ''}
                  onChange={(e) => setRetrieval({ ...retrieval, score_threshold: e.target.value === '' ? null : Number(e.target.value) })} />
              </label>
              <label className="flex items-center gap-2">
                <input type="checkbox" data-testid="kb-wizard-questions" checked={retrieval.use_generated_questions}
                  onChange={(e) => setRetrieval({ ...retrieval, use_generated_questions: e.target.checked })} />
                {t('knowledge.wizard.useGeneratedQuestions')}
              </label>
              {/* 31.5a：rerank 精排端点（回显全局默认，留空=跟随全局） */}
              <div className="flex flex-col gap-1 border-t pt-2 opacity-90">
                <span className="text-xs opacity-60">{t('knowledge.wizard.rerankTitle')}</span>
                <input className="rounded-md border px-3 py-1.5" data-testid="kb-wizard-rerank-model" placeholder={t('knowledge.wizard.rerankModel')}
                  value={rerank.model} onChange={(e) => setRerank({ ...rerank, model: e.target.value })} />
                <input className="rounded-md border px-3 py-1.5" data-testid="kb-wizard-rerank-url" placeholder={t('knowledge.wizard.rerankBaseUrl')}
                  value={rerank.base_url} onChange={(e) => setRerank({ ...rerank, base_url: e.target.value })} />
                <input className="rounded-md border px-3 py-1.5" type="password" data-testid="kb-wizard-rerank-key" placeholder={t('knowledge.wizard.rerankApiKey')}
                  value={rerank.api_key} onChange={(e) => setRerank({ ...rerank, api_key: e.target.value })} />
              </div>
              <label className="flex items-center gap-2">
                <input type="checkbox" data-testid="kb-wizard-enhance" checked={enhance.enabled}
                  onChange={(e) => setEnhance({ ...enhance, enabled: e.target.checked })} />
                {t('knowledge.wizard.enhanceEnabled')}
              </label>
              {enhance.enabled && (
                <>
                  <input className="rounded-md border px-3 py-1.5" data-testid="kb-wizard-enhance-model" placeholder={t('knowledge.wizard.enhanceModel')}
                    value={enhance.model} onChange={(e) => setEnhance({ ...enhance, model: e.target.value })} />
                  <input className="rounded-md border px-3 py-1.5" data-testid="kb-wizard-qcount" type="number" placeholder={t('knowledge.wizard.enhanceQuestionCount')}
                    value={enhance.question_count} onChange={(e) => setEnhance({ ...enhance, question_count: Number(e.target.value) })} />
                </>
              )}
            </div>
          )}
        </div>
        {errors.length > 0 && (
          <div className="kb-wizard__errors mt-2 text-sm text-red-500" data-testid="kb-wizard-errors">
            {errors.map(code => <p key={code}>{t(`knowledge.wizard.${code}`, { defaultValue: code })}</p>)}
          </div>
        )}
        <div className="kb-wizard__footer mt-4 flex justify-end gap-2">
          {step > 1 && (
            <button type="button" className="rounded-md border px-3 py-1.5 text-sm" data-testid="kb-wizard-prev" onClick={() => setStep(s => (s - 1) as 1 | 2)}>
              {t('knowledge.wizard.prev')}
            </button>
          )}
          {step < 3 ? (
            <button type="button" className="rounded-md border px-3 py-1.5 text-sm" data-testid="kb-wizard-next" onClick={next}>
              {t('knowledge.wizard.next')}
            </button>
          ) : (
            <button type="button" disabled={submitting} className="rounded-md border px-3 py-1.5 text-sm" data-testid="kb-wizard-submit" onClick={() => void submit()}>
              {t('knowledge.wizard.submit')}
            </button>
          )}
        </div>
      </div>
    </div>
  );
}
