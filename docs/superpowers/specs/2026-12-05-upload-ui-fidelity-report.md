# 上传链 UI 还原度对比报告（31.5m-ui）

> 日期：2026-12-05 · 对比对象：WeKnora frontend（Vue3 + TDesign）↔ 本仓 frontend（React + Tailwind）
> 范围：上传确认弹窗（UploadConfirmDialog.vue ↔ DocUploadFlow.tsx）、全局任务面板（upload-tasks/*.vue ↔ uploadTasks/*）、上传行为（uploadQueue/uploadTasksCore/uploadTasksState.ts ↔ uploadTasksState.ts）
> 方法：模板/样式/状态机逐区对照（LLM 结构化比对），非像素截图比对

## 1. 逐区还原度评分（满分 5）

| 区域 | WK 原文 | 本仓 | 还原度 | 依据 |
|---|---|---|---|---|
| 左栏文件清单 | sidebar-header + files-count + 继续添加下拉 + 文件项（图标/名称/相对路径/大小/移除）| 同构 | **5/5** | 三通道（文件/文件夹/URL）逐项一致；relativePath 子目录展示对齐 |
| 目的地选择 | destination-crumb 面包屑 + FolderPickerMenu 树（可新建）| destination 按钮 + 现有文档夹下拉 | **3.5/5** | 交互同位（点击展开→选择→回填面包屑）；差异：无文件夹树/新建（本仓 doc folder 能力为扁平路径），已用"现有夹集"替代 |
| 配置分区导航 | settings-nav：tags/parser/chunking/multimodal/asr/summary/question/graph + 状态徽标 + issue 圆点 | 五区同序（tags/chunking/multimodal/summary/question）+ 状态徽标 | **4.5/5** | 区序/徽标语义一致；parser（引擎规则+扫描件开关）/asr/graph 三区无后端能力，本批登记不做 |
| tags 区 | t-select multiple filterable（标签库）+ 空态/失败提示 | 标签胶囊多选 + 空态/失败提示 + 行内新建 | **4/5** | 选择交互一致；差异：WK 无行内新建（标签库在设置区管理），本仓就近新建为补充 |
| chunking 区 | strategy/size/overlap + separators 多选(8)/token_limit/languages(3)/父子开关+父块大小 | 全部字段逐一同值域 | **5/5** | 选项值一比一（含分隔符 8 项、语言 de/en/zh、父块 512-8192/step64）；试切预览透传全部字段 |
| multimodal 区 | 开关/视觉模型(必选)/描述语言(de/en/zh/ko/ru)/自定义指令/向量索引/图像管线 | 开关/视觉模型/描述语言(中文/英/한/Рус，对齐后端枚举) | **4/5** | 前四项对齐；自定义指令/图向量开关无后端能力（登记） |
| summary 区 | 开关 + 模型 | 开关（模型走全局默认） | **4/5** | 开关语义一致（summary_enabled 新链路）；模型位未暴露 |
| question 区 | 开关/模型/数量/自定义指令 | 同 | **5/5** | 逐字段一致 |
| 确认/取消 footer | 圆角按钮 + reparse/manual 模式文案切换 | 同（file/reparse 两模式） | **4.5/5** | 差异：manual 模式未并入弹窗（独立手写入口保留） |
| reparse 模式 | 源面板替换文件清单 + 确认带配置 | 同 | **5/5** | kb.doc.reparse 带覆盖真链 |
| 任务面板头部 | 36px 徽标(含环) + headline(上传/解析/完成/带问题四态) + 副标题 + 折叠 + 关闭确认 | 同 | **5/5** | headline/subline/badge 状态机 1:1 |
| 堆叠进度条 | 4 段（ready/active/failed/duplicate）+ 图例（count>0 过滤）| 同 | **5/5** | summarizeItems 1:1 移植 |
| 任务行 | 图标/名称/子夹/meta 相位文案/状态图标/操作（cancel/retry/open）| 同 | **5/5** | 相位机含 saving/duplicate/finalizing/deleted 语义 |
| 过滤/底部 | 全部-待处理页签 + 全部取消/重试失败 footer | 同 | **5/5** | |
| 队列行为 | 并发 3 + 同 KB 同尺寸串行（hash 去重配合）+ 轮询 3s/40 条/并发 4 + deleted 三连缺失判定 + pruneFinished | 同 | **5/5** | uploadQueue 逐函数移植（含 generation 防 clear 竞态） |

**加权总评：约 4.6/5。** 结构/交互/状态机层基本一比一；残差集中在「无对应后端能力的分区」与「文件夹树/模型选择」两处能力边界。

## 2. 字号/间距对齐（WK --app-text-* token 实测）

| 元素 | WK | 本仓（本批后） |
|---|---|---|
| 弹窗标题/分区标题 | 16px（xl） | 16px ✓ |
| 分区描述/表单标签/文件名 | 12px（sm） | 12px ✓ |
| 导航状态/文件大小/字段提示/预览卡片 | 11px（xs） | 11px ✓ |
| 文件清单标题/行名 | 13px（md） | 13px ✓ |
| footer 按钮 | 14px（base） | 14px ✓ |
| 任务面板标题/副标题/行名/行 meta | 16/12/13/11px | 同 ✓ |

（本批前弹窗整体用 Tailwind text-xs=12/text-sm=14，系统性大 1~2px——已全量替换为像素对齐值。）

## 3. 报错文案（中文化）

- 全部新增界面文案走 `t(key, { defaultValue: '中文' })`——zh 语言环境即中文，键缺失不再漏英文。
- 后端错误上抛处（appendFiles/upload/reparse/tags）统一落 `doc-upload-error` 区（红色 11px，同 WK field-hint 形态）；WS 错误帧 message 本身为中文（后端错误串中文口径既有约定）。

## 4. 已登记残留（不做的部分与理由）

1. **parser 引擎区 / asr 区 / graph 区**：用户拍板 parser 不做；asr 无音频 parser；graph 为独立 KB 类型（spec 登记回收条件）。
2. **目的地文件夹树/新建**：本仓 doc folder 为扁平路径，无树组件——后续如引入文件夹树 UI 再补。
3. **multimodal 自定义指令/图向量开关**：captioner 无 instructions 通道；图向量开关由 buildEmbedModel 能力判定承担。
4. **summary 模型位**：摘要模型走全局默认（enhance 单模型位由 question 区承担）。
5. **像素级视觉**：TDesign 组件（t-select/t-switch/t-popconfirm）以原生控件 + 同形态 Tailwind 复刻，间距/圆角/字号对齐 token，未逐像素校准阴影/动效曲线。
