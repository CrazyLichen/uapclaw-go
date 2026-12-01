# History Cursor 快照协议对齐设计（spec）

## 背景

个人版 web/Windows 客户端选择历史会话报"恢复会话失败"。根因：前端 `historyRestore.ts` 走 cursor 快照协议（订阅 `history.message` 事件 + 等 `status:'done'` 终止帧），要求**每帧 payload 顶层带 `session_id` 与 `has_more/next_cursor/snapshot_id/snapshot_end` 游标元数据**（`shouldProcessHistoryPayload` 顶层过滤 + `readHistoryCursorMeta` 必需 `has_more:boolean`）；Go 流式 history.get 只发 `{event_type, message, total_pages, page_idx}`，顶层无 session_id → 帧被前端静默丢弃、游标永缺 → `INVALID_HISTORY_RESPONSE` / 30s 超时 → 恢复失败。

同批修复 `session.get_metadata` 全链缺口（Windows 客户端 WS 直发报 unknown method）。

## 对齐面

### 1. cursor 读取层（session_history.py :843-1084 → session/history_cursor.go）

| Python | Go |
|---|---|
| `_encode_history_cursor`/`_decode_history_cursor`（json sort_keys → urlsafe base64 no-padding，v=1 版本校验） | `encodeHistoryCursor`/`decodeHistoryCursor`（手工字典序键序等价 sort_keys） |
| `_history_snapshot_id`（sha256(stream:dev:ino:end)） | `historySnapshotID` |
| `_cursor_stream_key`（sha256(sid\0subagent)） | `CursorStreamKey` |
| `_ensure_cursor_jsonl_path`（legacy history.json → JSONL 原子迁移一次） | `ensureCursorJSONLPath` |
| `_iter_reverse_jsonl_lines`（UTF-8 安全块倒扫；**生成器状态跨 yield 持久化**：data/searchEnd/tail/position，行内只收缩 searchEnd，块级推进换 data） | `reverseJSONLScanner.next` |
| `read_history_cursor_page`（首排空写队列→固定 snapshot_end→同 cursor 幂等→文件身份校验 dev/ino/end→is_restorable 过滤→limit 边界 `next_position=line_end`） | `ReadHistoryCursorPage` |
| `InvalidHistoryCursor`/`HistorySnapshotChanged` | 同名错误类型 |
| `get_conversation_history_cursor`（limit≤50 校验、subagent 透传） | `getConversationHistoryCursor`（handle_history.go） |

**边界语义（实测锚定）**：limit 边界 `next_position = line_end`（该行 '\n' 位置）→ 边界行成为下一页**首条**（不丢失不重复）；实测 7 条 limit 3 → `[6,5,4] → [3,2,1] → [0]`。

### 2. 流式 history.get（agent_ws_server.py:8587-8643 + handlers/session.py:1281-1390 → handle_history.go）

- `cursor_protocol = "cursor" in params`（**key 存在判定，null 也算**——Go 用 `json.RawMessage` 区分缺失/null）
- 每条消息帧与 done 帧 payload 补全：顶层 `session_id`、`subagent_id`、`cursor`（回填请求游标，空→null）、`next_cursor`（无更多→null）、`has_more`、`snapshot_id`、`snapshot_end`
- 错误帧：`{event_type:"history.message", status:"error", error, code:INVALID_HISTORY_CURSOR|HISTORY_SNAPSHOT_CHANGED, session_id, subagent_id, cursor}`（前端 `status==='error'` → onFailure）
- 旧 page_idx 协议保留（无 cursor key 时走 `getConversationHistory` 分支，帧同样补顶层 session_id 等字段，游标字段为 null）

### 3. session.get_metadata 全链

- `ReqMethodSessionGetMetadata` 枚举（全量 293→294）
- AgentServer `handleSessionGetMetadata`：guard 存活校验（归档/删除中拒绝）→ `ReadSessionMetadata` 直读盘 → 空=NOT_FOUND、缺 session_id=错误 → web 渠道附加 `queued_session_messages`/`can_continue_queued_session_messages`（`SessionMessageService.QueueStateForTarget`，对齐 agent_ws_server.py:2589-2604）
- web WS 注册薄代理（app_web_handlers.py:5690 同位）

## 已知偏差

| # | 偏差 | 理由 | 回收条件 |
|---|---|---|---|
| D-HC-1 | web 通道大记录分片（`split_history_record_for_stream` + `_part` + `HistoryRecordReassembler` 重组）未实现，单帧直发 | Go 侧历史写入为单条 JSONL 行（16KB+ 裁剪发生在写链），超大记录场景未观测 | 出现 wire 帧超限告警时移植 split |
| D-HC-2 | done 帧缺 `session_usage`（`load_history_session_usage` 无 Go 等价） | token 用量快照层未移植 | 领域二十一 token 快照章节 |
| D-HC-3 | 初始批次前置 `todo.updated` 快照未实现 | Go todo 快照读取面缺失 | todo 面对齐批 |
| D-HC-4 | `<file-content` 折叠（`collapse_file_content_blocks`）未实现 | Python 侧为大文件消息瘦身；Go 记录已在写链裁剪 | 观测到超大 user 消息时补 |
| D-HC-5 | Windows 平台 dev/ino 恒 0（`syscall.Stat_t` 无标准字段），快照校验退化为 size 比对 | 平台差异 | 需要强校验时用 ByHandleFileInformation |
| D-HC-6 | 全局 `FILE_LOCK`/`WRITE_QUEUE.join` 语义由"先 FlushHistoryQueue 再 stat"顺序近似 | Go 写链自带队列互斥，无跨协程文件锁 | 出现并发读写撕裂实证时补文件锁 |

## 测试

- session 包 6 例：编解码往返（含 Python sort_keys 键序）、版本校验、分页幂等/翻页链 `[6,5,4]→[3,2,1]→[0]`、追加不破坏快照/截断报变更、legacy JSON 迁移
- server 包 3 例：cursor 全字段帧 + 翻页 null 语义、非法游标错误帧、get_metadata 三态
- e2e：`TestHTTP会话生命周期链` 等既有套件回归
