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

// sanitizeIntInput 数字输入规整（30.9c 反馈⑥）：剥非数字与前导零（0500→500）
function sanitizeIntInput(raw: string): string {
  return raw.replace(/[^\d]/g, '').replace(/^0+(?=\d)/, '');
}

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
  // 创建失败后端错误透传（30.9c 反馈②：不再吞 message；chroma 运行库类错误映射中文指引）
  const [submitError, setSubmitError] = useState('');
  const [submitting, setSubmitting] = useState(false);
  // 试切预览：默认示例文本可替换；参数变更 debounce 500ms 调 kb.chunker.preview（spec §2.3）
  const [previewText, setPreviewText] = useState(SAMPLE_TEXT);
  const [previewChunks, setPreviewChunks] = useState<{ id: string; text: string }[]>([]);
  const [previewFailed, setPreviewFailed] = useState(false);
  const debounceRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(() => {
    if (!open) {
      setStep(1); setName(''); setErrors([]); setSubmitError('');
      setPreviewText(SAMPLE_TEXT); setPreviewChunks([]); setPreviewFailed(false);
      return;
    }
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
      void kbAdminApi.previewChunks(previewText, chunker)
        .then((chunks) => { setPreviewChunks(chunks); setPreviewFailed(false); })
        .catch(() => { setPreviewFailed(true); });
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
    setSubmitError('');
    try {
      const configJson = buildKBConfigJSON({ embedding, chunker, retrieval, enhance, rerank });
      await kbAdminApi.createKB({ id: '', name: name.trim(), kbType, configJson, folderPath: '' });
      onCreated();
      onClose();
    } catch (e) {
      // 30.9c 反馈②：后端错误透传；方案B——按结构化错误码分派中文指引
      // （CHROMA_RUNTIME_UNAVAILABLE，30.9c 反馈⑧）；payload 透传自 WebError
      const code = (e as { payload?: { error_code?: string } } | null)?.payload?.error_code;
      const msg = e instanceof Error ? e.message : String(e);
      if (code === 'CHROMA_RUNTIME_UNAVAILABLE' || /chroma runtime|ChromaDB AdminClient|local library/i.test(msg)) {
        setSubmitError(t('knowledge.wizard.chromaRuntimeError'));
      } else {
        setSubmitError(msg || t('knowledge.wizard.createFailed'));
      }
    } finally {
      setSubmitting(false);
    }
  }, [name, kbType, embedding, chunker, retrieval, enhance, rerank, onCreated, onClose, t]);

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
                    <button key={tp} type="button" className="flex-1 rounded-md border p-3 text-left"
                      title={t(tp === 'graph' ? 'knowledge.typeGraphDesc' : 'knowledge.typeDocumentDesc')}
                      data-testid={`kb-wizard-type-${tp}`}
                      onClick={() => setKbType(tp)}>
                      <span className={`font-medium${kbType === tp ? ' text-blue-600' : ''}`}>
                        {t(tp === 'graph' ? 'knowledge.typeGraph' : 'knowledge.typeDocument')}
                      </span>
                      {/* 30.9c 反馈③：库类型差异说明 */}
                      <span className="mt-1 block text-xs opacity-60">
                        {t(tp === 'graph' ? 'knowledge.typeGraphDesc' : 'knowledge.typeDocumentDesc')}
                      </span>
                    </button>
                  ))}
                </div>
              </div>
            </div>
          )}
          {step === 2 && (
            // 30.9c 反馈⑤/⑥：单列布局（参数区在上，预览区铺满）；输入框补 label
            <div className="flex flex-col gap-3 text-sm">
              <div className="grid grid-cols-3 gap-3">
                <label className="flex flex-col gap-1">
                  {t('knowledge.wizard.embeddingModelLabel')}
                  <input className="rounded-md border px-3 py-1.5" data-testid="kb-wizard-emb-model"
                    value={embedding.model_name} onChange={(e) => setEmbedding({ ...embedding, model_name: e.target.value })} />
                </label>
                <label className="flex flex-col gap-1">
                  {t('knowledge.wizard.embeddingBaseUrlLabel')}
                  <input className="rounded-md border px-3 py-1.5" data-testid="kb-wizard-emb-url"
                    value={embedding.base_url} onChange={(e) => setEmbedding({ ...embedding, base_url: e.target.value })} />
                </label>
                <label className="flex flex-col gap-1">
                  {t('knowledge.wizard.embeddingApiKeyLabel')}
                  <input className="rounded-md border px-3 py-1.5" type="password" data-testid="kb-wizard-emb-key"
                    value={embedding.api_key} onChange={(e) => setEmbedding({ ...embedding, api_key: e.target.value })} />
                </label>
                <label className="flex flex-col gap-1">
                  {t('knowledge.wizard.chunkSizeLabel')}
                  <input className="rounded-md border px-3 py-1.5" data-testid="kb-wizard-chunk-size" type="number" min={1}
                    value={chunker.chunk_size > 0 ? chunker.chunk_size : ''}
                    onChange={(e) => setChunker({ ...chunker, chunk_size: Number(sanitizeIntInput(e.target.value)) })} />
                </label>
                <label className="flex flex-col gap-1">
                  {t('knowledge.wizard.chunkOverlapLabel')}
                  <input className="rounded-md border px-3 py-1.5" data-testid="kb-wizard-chunk-overlap" type="number" min={0}
                    value={chunker.chunk_overlap > 0 ? chunker.chunk_overlap : ''}
                    onChange={(e) => setChunker({ ...chunker, chunk_overlap: Number(sanitizeIntInput(e.target.value)) })} />
                </label>
              </div>
              <div className="kb-wizard__preview flex flex-1 flex-col border rounded-md p-3" data-testid="kb-wizard-preview">
                <div className="flex items-center justify-between text-sm">
                  <span>{t('knowledge.wizard.previewTitle')}</span>
                  <button type="button" className="text-xs opacity-60" data-testid="kb-wizard-preview-reset" onClick={() => setPreviewText(SAMPLE_TEXT)}>
                    {t('knowledge.wizard.previewReset')}
                  </button>
                </div>
                {/* 30.9c 反馈⑤：预览说明 */}
                <p className="mt-1 text-xs opacity-60">{t('knowledge.wizard.previewHint')}</p>
                <textarea className="mt-2 h-20 rounded border p-2 text-xs" data-testid="kb-wizard-preview-text"
                  value={previewText} onChange={(e) => setPreviewText(e.target.value)} placeholder={t('knowledge.wizard.previewPlaceholder')} />
                {previewFailed && (
                  <p className="mt-2 text-xs text-red-500" data-testid="kb-wizard-preview-failed">{t('knowledge.wizard.previewFailed')}</p>
                )}
                {/* 30.9c 反馈⑤：分块卡片（块序号+字符数+内容），切分边界可见 */}
                <ul className="mt-2 flex-1 overflow-y-auto text-xs" data-testid="kb-wizard-preview-chunks">
                  {previewChunks.map((c, i) => (
                    <li key={c.id} className="mb-1.5 rounded border bg-neutral-50 p-1.5 dark:bg-neutral-800">
                      <span className="mr-2 font-medium opacity-70">{t('knowledge.wizard.chunkIndex', { index: i + 1, length: c.text.length })}</span>
                      <span className="opacity-80">{c.text}</span>
                    </li>
                  ))}
                </ul>
              </div>
            </div>
          )}
          {step === 3 && (
            <div className="flex flex-col gap-3 text-sm">
              <label className="flex flex-col gap-1">
                {t('knowledge.wizard.topK')}
                <input className="rounded-md border px-3 py-1.5" data-testid="kb-wizard-topk" type="number" min={1}
                  value={retrieval.top_k} onChange={(e) => setRetrieval({ ...retrieval, top_k: Number(sanitizeIntInput(e.target.value)) })} />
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
                  <label className="flex flex-col gap-1">
                    {t('knowledge.wizard.enhanceModelLabel')}
                    <input className="rounded-md border px-3 py-1.5" data-testid="kb-wizard-enhance-model"
                      value={enhance.model} onChange={(e) => setEnhance({ ...enhance, model: e.target.value })} />
                  </label>
                  <label className="flex flex-col gap-1">
                    {/* 30.9c 反馈⑦：question_count 说明（默认 3、上限 10） */}
                    {t('knowledge.wizard.enhanceQuestionCountLabel')}
                    <input className="rounded-md border px-3 py-1.5" data-testid="kb-wizard-qcount" type="number" min={1} max={10}
                      value={enhance.question_count > 0 ? enhance.question_count : ''}
                      onChange={(e) => setEnhance({ ...enhance, question_count: Number(sanitizeIntInput(e.target.value)) })} />
                    <span className="text-xs opacity-60">{t('knowledge.wizard.enhanceQuestionCountHint')}</span>
                  </label>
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
        {/* 30.9c 反馈②：创建失败后端错误透传（chroma 运行库类错误已映射中文指引） */}
        {submitError && (
          <p className="mt-2 text-sm text-red-500" data-testid="kb-wizard-submit-error">{submitError}</p>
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
