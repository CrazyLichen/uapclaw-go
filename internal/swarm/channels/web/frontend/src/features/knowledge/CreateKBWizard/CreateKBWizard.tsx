// CreateKBWizard 整页创建表单（对齐专家页签创建形态：FormPageLayout + Section 分区；
// 31.5m 反馈⑦：删除「模型与切分」「检索参数」两个分区——embedding 三字段平铺在
// 库类型之下，「基本信息」标题随字段平铺取消，检索/增强随文档级上传下发）
import { useCallback, useEffect, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { ChevronDown, ChevronUp } from 'lucide-react';
import { FormPageLayout } from '../../../components/ConnectorMarket/FormPageLayout';
import { buildKBConfigJSON, validateWizardStep } from '../knowledgePresentation';
import type { WizardEmbeddingConfig } from '../knowledgePresentation';
import { kbAdminApi } from '../api/kbAdminApi';

// 试切预览默认示例文本（循环 12 段 ~1080 字：默认 500/50 参数下能切出 3 块，预览效果可见）

// DEFAULT_EMBEDDING embedding 默认表单（provider/model 由用户填，回填默认值只是骨架）
const DEFAULT_EMBEDDING: WizardEmbeddingConfig = { provider: 'openai', model_name: '', base_url: '', api_key: '' };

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
  const [errors, setErrors] = useState<string[]>([]);
  // 创建失败后端错误透传（30.9c 反馈②：不再吞 message；chroma 运行库类错误映射中文指引）
  const [submitError, setSubmitError] = useState('');
  const [submitting, setSubmitting] = useState(false);
  useEffect(() => {
    if (!open) {
      setName(''); setErrors([]); setSubmitError('');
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
    }).catch(() => { /* 全局默认拉取失败 → 保持空表单（跟随全局语义不变） */ });
  }, [open]);


  const submit = useCallback(async () => {
    // 整页表单：提交时校验（31.5m：仅库名称/类型——检索/增强随文档级上传下发）
    const ctx = { name, kb_type: kbType };
    const errs = [...validateWizardStep(1, ctx)];
    if (errs.length > 0) { setErrors(errs); return; }
    setErrors([]);
    setSubmitting(true);
    setSubmitError('');
    try {
      // 31.5m：创建 config 只携带 embedding（切分/检索/增强随文档级上传下发）
      const configJson = buildKBConfigJSON({ embedding });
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
  }, [name, kbType, embedding, onCreated, onClose, t]);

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
          {/* 31.5m 反馈⑦：字段平铺有序排列——库名称/库类型/embedding，无「基本信息」分区标题 */}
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
            {/* 31.5m 反馈⑦：embedding 配置置于库类型之下（原「模型与切分」分区摘除） */}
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
            </div>
            {/* 31.5m 反馈⑥：检索参数/增强分区删除——切分与增强随上传文档级配置 */}
          </div>
        </form>
      </FormPageLayout>
    </div>
  );
}
