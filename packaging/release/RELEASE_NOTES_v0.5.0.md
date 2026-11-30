# uapclaw-go v0.5.0 发布说明

v0.4.1 之后的第 6 个功能版本，共 **380+ 个提交**，主线是「知识库管理面」与「问题诊断工作流」两大领域落地，附带 PersonalContext 编排、前端设备目录与多项稳定性修复。

## 新增

### 知识库管理面（领域 30）
1. **KB 管理页签**：五表 SQLite 台账（kb_info/kb_doc/kb_chunk/kb_task/kb_oplog）+ `kb.kb.*` / `kb.doc.*` / `kb.task.*` 全族 WS 方法，创建向导、列表/置顶、文档上传、任务进度事件全链可用（30.1–30.9a）
2. **检索编排层 rerank 阶段**（31.5a）：`config.yaml` 全局 rerank 段 + per-KB 覆盖；KB 检索单一 hook 出口，失败降级原序；创建向导 embed/rerank 回显与全局默认查询
3. **系统内置知识库**：app 启动装配期幂等 upsert `sys-diagnosis-business`（业务库，库级写锁）与 `sys-diagnosis-history`（历史工单库，全锁）两个系统库，embedding 指纹对比自动重建
4. **文档后处理**：enhance 后处理（问题扩展）、三状态字段、enhance_model 三级匹配（30.4）；ChunkEditor 落 indexer 层、聚合同文全等去重（30.6）

### 问题诊断工作流（领域 31）
5. **诊断工作流地基**：orchestration/diagnosis 包、`IsWorkflowMode`、ProblemInput/DiagnosisState（31.1）
6. **IntentNode 意图节点**：三漏斗（别名精确匹配 / embedding 近邻 / 解析提示采信）、挂起/恢复收敛信箱、固定模板中断卡、视觉现象特征抽取（31.3）
7. **判别式引导**：引导问题生成 / 引导版归并 / 改写触发闩锁，与 KBSearchNode 并轨（31.4）
8. **KBSearchNode 双检索节点**：History/Business 共享执行体——判方向状态转移表、挂起标记恢复消费、改写闩锁升级、引用溯源渲染（历史工单/业务文档两形态）、rerank_score 阈值粗筛编排层化（31.5）

### PersonalContext（24.3a）
9. **个人上下文编排**：ContextPipelineService 全量移植（语义重组计划/导航渲染/链接重写/队列完成项/相关文档/验证发布件带）、游标选择、Host coreRuntime 真身注入、AgentServer 入口端到端集成

### 前端
10. **设备目录**：equipment catalog 前端页签与 WS 全链（30.9a 系列）
11. KB 管理页签、创建向导（含 rerank 表单与回显）、诊断工作流 WS 协议前端产物重构建

## 修复
12. **知识库检索**：13.28 GraphKB 三处潜伏缺陷修复（sqlite Indexer 落 IndexName 剥 `_chunks` 后缀 / GraphRetriever 动态腿绑定与能力面穿透 / SetCollectionName 幂等建表）；`kb.doc.upload` 代理错误码透传（KB_READONLY/KB_SEALED 不再折叠 INTERNAL_ERROR）
13. **上下文引擎**：模型热切换后压缩器模型传播（模板段处理器重绑 + 引擎段 UpdateModelContext），消除压缩静默 noop 窗口无界增长
14. **配置面板**：`config.save_all` 携带 models 数组时被静默丢弃（27.4）
15. **交互链路**：交互标识 chunk 提取桥接（ask_user 可见可恢复）；嵌套流式信封恢复；duplex 问答闭环多项假服务修正
16. **工作区**：非交互环境（CI/管道）初始化误取消致 HTTP 全链 404 根因闭环（EOF 默认继续 + term.IsTerminal 精确判定）

## 工程基建
17. **覆盖率门禁升级**：单测+集成合并口径（coverage-gate 作业），集成测试 AST 调用分析 + 覆盖交叉验证双层门禁
18. CI 稳定性：mupdf 依赖安装三次重试、coverage-integ 工件补传、多起 CI-only 时序/竞态修复

## 已知限制
- 领域 31 的图 runner 装配（31.9）与真模型联调（31.12）在后续版本交付，本版诊断工作流节点与知识库底座已就绪
- 24.3a PersonalContext 部分挂账（补全授权/embedding/三桩闭合）⤵️ 24.3b/24.3c

## 资产
- `uapclaw-0.5.0-linux-amd64.tar.gz`（内嵌 Web 前端，解压即用）
- `uapclaw-0.5.0-windows-amd64.zip`
- `sha256sums.txt`
