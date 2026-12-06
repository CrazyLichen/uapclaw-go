// PanelErrorBoundary 面板级错误边界（覆盖知识库定位查看器/片段详情弹层）：
// 渲染异常时只退回本面板的关闭兜底（关闭按钮回调由调用方注入），不再上抛到
// App 级 ErrorBoundary（其唯一恢复手段是整页 reload——即用户看到的
// 「没办法返回，只能刷新界面」）。resetKey 变化时自动复位。
import { Component, type ReactNode } from 'react';
import { useTranslation } from 'react-i18next';

interface PanelErrorBoundaryProps {
  children: ReactNode;
  // onClose 异常兜底的关闭回调（通常 = 关闭定位视图/弹层）
  onClose: () => void;
  // resetKey 打开对象变化时复位（如 doc/chunk id）
  resetKey?: string;
}

interface PanelErrorBoundaryState {
  hasError: boolean;
}

// PanelErrorFallback 兜底视图（函数组件取 i18n 文案）
function PanelErrorFallback({ onClose }: { onClose: () => void }) {
  const { t } = useTranslation();
  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60">
      <div className="card max-w-md p-6 text-sm" data-testid="panel-error-fallback">
        <p className="mb-4 text-text" data-testid="panel-error-fallback-message">{t('knowledge.locateRenderError')}</p>
        <button
          type="button"
          className="rounded border px-3 py-1"
          data-testid="panel-error-fallback-close"
          onClick={() => {
            onClose();
          }}
        >
          {t('knowledge.close')}
        </button>
      </div>
    </div>
  );
}

export class PanelErrorBoundary extends Component<PanelErrorBoundaryProps, PanelErrorBoundaryState> {
  constructor(props: PanelErrorBoundaryProps) {
    super(props);
    this.state = { hasError: false };
  }

  static getDerivedStateFromError(): PanelErrorBoundaryState {
    return { hasError: true };
  }

  componentDidUpdate(prevProps: PanelErrorBoundaryProps) {
    if (prevProps.resetKey !== this.props.resetKey && this.state.hasError) {
      this.setState({ hasError: false });
    }
  }

  render() {
    if (this.state.hasError) {
      return <PanelErrorFallback onClose={() => { this.setState({ hasError: false }); this.props.onClose(); }} />;
    }
    return this.props.children;
  }
}
