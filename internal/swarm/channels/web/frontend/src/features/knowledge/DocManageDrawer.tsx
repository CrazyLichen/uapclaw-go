// DocManageDrawer 文档管理抽屉（31.5b：对齐专家编辑页连接器选择抽屉形态——FormDrawer 右侧抽屉）。
// 内容复用 DocDetailContent 全量管理面：下载/预览/重解析/重新生成摘要 + 分块列表（编辑/版本回滚）。
// 关闭/变更回调由父级消费（关闭时刷新文档树状态徽标）。
import { FormDrawer } from '../../components/ui';
import { DocDetailContent } from './DocDetailContent';

// DocManageDrawerProps 抽屉入参
interface DocManageDrawerProps {
  kbId: string;
  docId: string;
  fileName: string;
  onClose: () => void;
  // onChanged 抽屉内发生解析动作（重解析等）后回调（父级刷新树）
  onChanged?: () => void;
}

export function DocManageDrawer({ kbId, docId, fileName, onClose, onChanged }: DocManageDrawerProps) {
  return (
    <FormDrawer
      title={fileName}
      testId="kb-doc-manage-drawer"
      width={760}
      onClose={onClose}
      // 无确认/取消语义（管理面自带操作按钮）；空 fragment 占位绕开 FormDrawer 的默认 footer
      footer={<></>}
      bodyClassName="form-drawer__body--flush"
    >
      <div className="flex h-full min-h-0 flex-col" data-testid="kb-doc-manage-drawer-body">
        <DocDetailContent
          kbId={kbId}
          docId={docId}
          onBack={() => { onChanged?.(); onClose(); }}
        />
      </div>
    </FormDrawer>
  );
}
