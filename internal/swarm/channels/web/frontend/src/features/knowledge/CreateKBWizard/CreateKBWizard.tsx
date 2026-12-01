// CreateKBWizard 整页创建表单（对齐专家页签创建形态：FormPageLayout + Section 分区，
// 取消原三步弹窗的分步导航；三个分区对应原 step1/2/3：基本信息 / 模型与切分 / 检索参数；
// MultiKB 不做创建实体——类型只有 document/graph）
import { useCallback, useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { ChevronDown, ChevronUp } from 'lucide-react';
import type { ReactNode } from 'react';
import { FormPageLayout } from '../../../components/ConnectorMarket/FormPageLayout';
import { buildKBConfigJSON, validateWizardStep } from '../knowledgePresentation';
import type {
  WizardChunkerConfig, WizardEmbeddingConfig, WizardEnhanceConfig, WizardRerankConfig, WizardRetrievalConfig,
} from '../knowledgePresentation';
import { kbAdminApi } from '../api/kbAdminApi';

// 试切预览默认示例文本（循环 12 段 ~1080 字：默认 500/50 参数下能切出 3 块，预览效果可见）
const SAMPLE_TEXT = '知识库用于组织相关资料，并统一配置分块、向量模型与检索索引。文件、网页等内容作为知识条目管理，入库后按配置解析和建立索引。不同知识库可以使用独立的处理配置。提问时可限定检索范围。'.repeat(12);

// DEFAULT_EMBEDDING embedding 默认表单（provider/model 由用户填，回填默认值只是骨架）
const DEFAULT_EMBEDDING: WizardEmbeddingConfig = { provider: 'openai', model_name: '', base_url: '', api_key: '' };
// DEFAULT_CHUNKER 创建表单默认切分配置（type 对齐后端唯一支持的 text，chunk_service.Preview/解析链
// 仅接受 text——'char' 会报「暂仅支持 text 切分器」KB_INTERNAL）
const DEFAULT_CHUNKER: WizardChunkerConfig = { type: 'text', chunk_size: 500, chunk_overlap: 50 };
const DEFAULT_RETRIEVAL: WizardRetrievalConfig = { top_k: 5, score_threshold: null, index_type: 'vector', use_generated_questions: true };
const DEFAULT_ENHANCE: WizardEnhanceConfig = { model: '', question_count: 3, enabled: true };
// DEFAULT_RERANK rerank 表单（31.5a：打开表单时回显 kb.global.defaults，留空=跟随全局）
const DEFAULT_RERANK: WizardRerankConfig = { api_key: '', base_url: '', model: '' };

// sanitizeIntInput 数字输入规整（30.9c 反馈⑥）：剥非数字与前导零（0500→500）
function sanitizeIntInput(raw: string): string {
  return raw.replace(/[^\d]/g, '').replace(/^0+(?=\d)/, '');
}

// Section 表单分区（对齐专家编辑页 AgentEditor Section 形态：无序号、黑色 14px semibold 标题、
// 可折叠分区 chevron 在标题左侧；optional=true 时标题尾缀"（可选）"）
function Section({ title, optional, collapsible, isOpen, onToggle, children }: {
  title: string;
  optional?: boolean;
  collapsible?: boolean;
  isOpen?: boolean;
  onToggle?: () => void;
  children: ReactNode;
}) {
  const { t } = useTranslation();
  const open = collapsible ? isOpen : true;
  return (
    <section className="kb-wizard__section mb-6" data-testid="kb-wizard-section">
      <div className="mb-3 flex items-center gap-2">
        {collapsible && (
          <button
            type="button"
            className="shrink-0 text-text-muted hover:text-text"
            aria-expanded={open}
            onClick={onToggle}
          >
            {open ? <ChevronUp size={16} /> : <ChevronDown size={16} />}
          </button>
        )}
        <h2 className="text-[14px] font-semibold leading-[22px] text-text">
          {title}{optional ? t('common.optional') : ''}
        </h2>
      </div>
      {open && children}
    </section>
  );
}

// CreateKBWizardProps 向导入参
interface CreateKBWizardProps {
  open: boolean;
  onClose: () => void;
  onCreated: () => void;
}

export function CreateKBWizard({ open, onClose, onCreated }: CreateKBWizardProps) {
  const { t } = useTranslation();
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
  // 预览失败信息（前端校验先行：overlap≥size / size≤0 直接拦；后端错误透传原文）
  const [previewError, setPreviewError] = useState('');
  // 30.10 反馈③：模型与切分分区默认折叠（基本不用配置），点标题展开；
  // 31.5b：检索参数分区同样默认折叠（可选配置），对齐专家编辑页折叠形态
  const [section2Open, setSection2Open] = useState(false);
  const [section3Open, setSection3Open] = useState(false);
  const debounceRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(() => {
    if (!open) {
      setName(''); setErrors([]); setSubmitError('');
      setPreviewText(SAMPLE_TEXT); setPreviewChunks([]); setPreviewError('');
      return;
    }
  }, [open]);

  // 31.5a：表单打开时拉取全局 embed/rerank 默认回显（embedding 仅回填空字段，用户改过不覆盖）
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
    // 折叠态不发预览请求（30.10 反馈③：收起=基本不用配置）
    if (!open || !section2Open) { setPreviewChunks([]); setPreviewError(''); return; }
    if (debounceRef.current) clearTimeout(debounceRef.current);
    // 前端校验先行（30.10 反馈②：overlap≥size 后端报 KB_INTERNAL 不透明，先拦并给出明确文案）
    if (chunker.chunk_size <= 0) {
      setPreviewChunks([]); setPreviewError(t('knowledge.wizard.chunkSizePositive'));
      return;
    }
    if (chunker.chunk_overlap >= chunker.chunk_size) {
      setPreviewChunks([]); setPreviewError(t('knowledge.wizard.overlapLeSize'));
      return;
    }
    setPreviewError('');
    debounceRef.current = setTimeout(() => {
      void kbAdminApi.previewChunks(previewText, chunker)
        .then((chunks) => { setPreviewChunks(chunks); setPreviewError(''); })
        .catch((e) => {
          // 后端错误透传原文（如 chunk_overlap must be less than chunk_size）
          setPreviewChunks([]);
          setPreviewError(e instanceof Error && e.message ? e.message : t('knowledge.wizard.previewFailed'));
        });
    }, 500);
    return () => { if (debounceRef.current) clearTimeout(debounceRef.current); };
  }, [open, section2Open, previewText, chunker, t]);

  const submit = useCallback(async () => {
    // 整页表单：提交时一次性校验三个分区（原分步 next 的 validateWizardStep 1/2/3 合并）
    const ctx = { name, kb_type: kbType, chunker, retrieval: { top_k: retrieval.top_k } };
    const errs = [
      ...validateWizardStep(1, ctx),
      ...validateWizardStep(2, ctx),
      ...validateWizardStep(3, ctx),
    ];
    if (errs.length > 0) { setErrors(errs); return; }
    setErrors([]);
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
    // flex 撑满宿主（page-content），form-page-layout height:100% 才能生效 → body 区可滚动
    <div className="kb-wizard flex min-h-0 flex-1 flex-col" data-testid="kb-wizard">
      <FormPageLayout
        onBack={onClose}
        title={t('knowledge.wizard.title')}
        testId="kb-wizard-page"
        onConfirm={() => void submit()}
        cancelLabel={t('common.cancel')}
        confirmLabel={t('knowledge.wizard.submit')}
        confirmLoading={submitting}
        footerSlot={
          <>
            {errors.length > 0 && (
              <div className="kb-wizard__errors text-sm text-red-500" data-testid="kb-wizard-errors">
                {errors.map(code => <p key={code}>{t(`knowledge.wizard.${code}`, { defaultValue: code })}</p>)}
              </div>
            )}
            {/* 30.9c 反馈②：创建失败后端错误透传（chroma 运行库类错误已映射中文指引） */}
            {submitError && (
              <p className="text-sm text-red-500" data-testid="kb-wizard-submit-error">{submitError}</p>
            )}
          </>
        }
      >
        <form data-testid="kb-wizard-form" onSubmit={(e) => { e.preventDefault(); void submit(); }}>
          <Section title={t('knowledge.wizard.step1')}>
            <div className="flex flex-col gap-3 text-sm">
              <label className="flex flex-col gap-1">
                {t('knowledge.wizard.nameLabel')}
                <input className="rounded-md border px-3 py-1.5" data-testid="kb-wizard-name" value={name} onChange={(e) => setName(e.target.value)} />
              </label>
              <div className="flex flex-col gap-1">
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
          </Section>
          {/* 30.9c 反馈⑤/⑥：单列布局（参数区在上，预览区铺满）；输入框补 label；
              30.10/31.5b：分区默认折叠 + （可选）标注，对齐专家编辑页折叠形态 */}
          <Section
            title={t('knowledge.wizard.step2')}
            optional
            collapsible
            isOpen={section2Open}
            onToggle={() => setSection2Open((v) => !v)}
          >
            {section2Open && (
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
              <div className="kb-wizard__preview flex flex-col border rounded-md p-3" data-testid="kb-wizard-preview">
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
                {previewError && (
                  <p className="mt-2 text-xs text-red-500" data-testid="kb-wizard-preview-failed">{previewError}</p>
                )}
                {/* 30.9c 反馈⑤：分块卡片（块序号+字符数+内容），切分边界可见；
                    30.10 反馈③：相邻块重叠尾部高亮（与下一块开头重复的部分） */}
                <ul className="mt-2 max-h-60 overflow-y-auto text-xs" data-testid="kb-wizard-preview-chunks">
                  {previewChunks.map((c, i) => {
                    const overlapLen = i < previewChunks.length - 1
                      ? Math.min(chunker.chunk_overlap, c.text.length)
                      : 0;
                    const head = overlapLen > 0 ? c.text.slice(0, c.text.length - overlapLen) : c.text;
                    const tail = overlapLen > 0 ? c.text.slice(c.text.length - overlapLen) : '';
                    return (
                      <li key={c.id} className="mb-1.5 rounded border bg-neutral-50 p-1.5 dark:bg-neutral-800">
                        <span className="mr-2 font-medium opacity-70">{t('knowledge.wizard.chunkIndex', { index: i + 1, length: c.text.length })}</span>
                        <span className="opacity-80">{head}</span>
                        {tail && <span className="bg-yellow-200 text-amber-900 dark:bg-yellow-700/50 dark:text-amber-100">{tail}</span>}
                      </li>
                    );
                  })}
                </ul>
              </div>
            </div>
            )}
          </Section>
          <Section
            title={t('knowledge.wizard.step3')}
            optional
            collapsible
            isOpen={section3Open}
            onToggle={() => setSection3Open((v) => !v)}
          >
            {section3Open && (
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
          </Section>
        </form>
      </FormPageLayout>
    </div>
  );
}
