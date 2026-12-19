// Package session 内的产品会话级 token 用量持久台账。
//
// 对应 Python 代码：jiuwenswarm/server/runtime/session/session_token_usage.py（227 行）+
// jiuwenswarm/common/sqlite_config.py（normalize_journal_mode/workspace_sqlite_journal_mode，
// Go 侧仅本文件消费，随本文件落——一文件对一文件例外同 session_message_store.go 先例，
// 落位偏差见 24.14b spec D-12：Python 目录 server/runtime/session/ 的 Go 同家是
// internal/swarm/server/session/）。
//
// 文件目录：
//
//	session/
//	├── session_token_usage.go       # 本文件：Ledger + 记账入口 + 归类
//	└── session_token_usage_test.go # 单测
package session

// ──────────────────────────── 导入 ────────────────────────────

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	common "github.com/uapclaw/uapclaw-go/internal/common"
	"github.com/uapclaw/uapclaw-go/internal/common/hooks"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/runtime/session/lifecycle"

	_ "github.com/mattn/go-sqlite3"
)

// ──────────────────────────── 常量 ────────────────────────────

// tokenUsageLogComponent 日志组件（server/session 面）
const tokenUsageLogComponent = logger.ComponentAgentServer

// maxTokenCount token 计数上限（2^53-1，防 JSON 数字精度丢失）。
// Python: _MAX_TOKEN_COUNT
const maxTokenCount = (1 << 53) - 1

// usageCategories 记账分类白名单。
// Python: _CATEGORIES = ("main", "others")
var usageCategories = []string{"main", "others"}

// ──────────────────────────── 结构体 ────────────────────────────

// SessionTokenUsageLedger 以 Core 模型调用 request ID 为主键的 SQLite 台账。
// Python: session_token_usage.py:51 SessionTokenUsageLedger
type SessionTokenUsageLedger struct {
	// path 库文件路径（<session_dir>/session_token_usage.sqlite3）
	path string
	// sessionID 产品会话标识
	sessionID string
	// journalMode WAL / DELETE
	journalMode string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSessionTokenUsageLedger 构造台账。journalMode 非法时 panic（对齐 Python
// normalize_journal_mode 在 __init__ 内 raise ValueError）。
func NewSessionTokenUsageLedger(sessionDir, sessionID, journalMode string) *SessionTokenUsageLedger {
	return &SessionTokenUsageLedger{
		path:        filepath.Join(sessionDir, "session_token_usage.sqlite3"),
		sessionID:   sessionID,
		journalMode: normalizeJournalMode(journalMode),
	}
}

// ClassifyUsageOwner 把一次模型调用归入主 Agent（main）或协作者（others）累计。
// Python: session_token_usage.py:25 classify_usage_owner（七分支顺序不可调整）
func ClassifyUsageOwner(attribution map[string]any, fallbackRole string) string {
	if attribution == nil {
		attribution = map[string]any{}
	}
	role := strings.ToLower(strings.TrimSpace(attrString(attribution, "role")))
	if role == "" {
		role = strings.ToLower(strings.TrimSpace(fallbackRole))
	}
	if strings.TrimSpace(attrString(attribution, "delegation_id")) != "" {
		return "others"
	}
	if role == "leader" {
		return "main"
	}
	if role == "teammate" {
		return "others"
	}
	if depth, ok := attrInt(attribution, "depth"); ok && depth > 0 {
		return "others"
	}
	for _, key := range []string{"parent_invocation_id", "delegation_id"} {
		if strings.TrimSpace(attrString(attribution, key)) != "" {
			return "others"
		}
	}
	if path, ok := attribution["agent_path"].([]any); ok && len(path) > 1 {
		return "others"
	}
	if strings.TrimSpace(attrString(attribution, "member_name")) != "" {
		return "others"
	}
	return "main"
}

// RecordSessionTokenUsage 记一次 provider 结果到持久产品会话。
// Python: session_token_usage.py:194 record_session_token_usage
func RecordSessionTokenUsage(sessionID, requestID string, attribution map[string]any,
	inputTokens, outputTokens any, fallbackRole string) error {
	sessionDir, ok := resolveSessionDirForUsage(sessionID)
	if !ok {
		return fmt.Errorf("invalid session_id")
	}
	unlock, err := lifecycle.ResourceLock("session", sessionID)
	if err != nil {
		return fmt.Errorf("session lock failed: %w", err)
	}
	defer unlock()
	if err := lifecycle.WriteGuard(sessionID, nil); err != nil {
		return fmt.Errorf("session write guard: %w", err)
	}
	ledger := NewSessionTokenUsageLedger(sessionDir, sessionID, workspaceSqliteJournalMode())
	return ledger.Record(requestID, ClassifyUsageOwner(attribution, fallbackRole), inputTokens, outputTokens)
}

// GetSessionTokenUsage 读产品会话的持久累计用量快照。
// Python: session_token_usage.py:219 get_session_token_usage
func GetSessionTokenUsage(sessionID string) map[string]any {
	sessionDir, ok := resolveSessionDirForUsage(sessionID)
	if !ok {
		return emptyUsageSnapshot(sessionID)
	}
	ledger := NewSessionTokenUsageLedger(sessionDir, sessionID, workspaceSqliteJournalMode())
	return ledger.Snapshot()
}

// Record 记一笔用量（request_id 幂等；category 白名单；越界 token 记 NULL）。
// Python: session_token_usage.py:67 record——步骤顺序不可调整。
func (l *SessionTokenUsageLedger) Record(requestID, category string, inputTokens, outputTokens any) error {
	normalizedRequestID := strings.TrimSpace(requestID)
	if normalizedRequestID == "" {
		return fmt.Errorf("request_id is required")
	}
	categoryValid := false
	for _, allowed := range usageCategories {
		if category == allowed {
			categoryValid = true
			break
		}
	}
	if !categoryValid {
		return fmt.Errorf("unsupported usage category")
	}
	safeInput := normalizeTokenCount(inputTokens)
	safeOutput := normalizeTokenCount(outputTokens)
	if err := os.MkdirAll(filepath.Dir(l.path), 0o755); err != nil {
		return fmt.Errorf("create session dir: %w", err)
	}
	db, err := l.connect()
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.Exec(`PRAGMA busy_timeout = 10000`); err != nil {
		return err
	}
	if _, err := db.Exec("PRAGMA journal_mode = " + l.journalMode); err != nil {
		return err
	}
	statements := []string{
		`CREATE TABLE IF NOT EXISTS usage_events (
			request_id TEXT PRIMARY KEY,
			category TEXT NOT NULL CHECK (category IN ('main', 'others')),
			input_tokens INTEGER,
			output_tokens INTEGER
		)`,
		`CREATE TABLE IF NOT EXISTS usage_state (
			singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
			revision INTEGER NOT NULL
		)`,
		`INSERT OR IGNORE INTO usage_state VALUES (1, 0)`,
	}
	for _, stmt := range statements {
		if _, err := db.Exec(stmt); err != nil {
			return err
		}
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	result, err := tx.Exec(
		`INSERT OR IGNORE INTO usage_events (request_id, category, input_tokens, output_tokens)
		 VALUES (?, ?, ?, ?)`,
		normalizedRequestID, category, safeInput, safeOutput)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	if rows, _ := result.RowsAffected(); rows > 0 {
		if _, err := tx.Exec(`UPDATE usage_state SET revision = revision + 1 WHERE singleton = 1`); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

// Snapshot 读累计用量快照（main/others 两分类聚合）。
// Python: session_token_usage.py:109 snapshot + :136 _snapshot + :162 _empty_snapshot
func (l *SessionTokenUsageLedger) Snapshot() map[string]any {
	if _, err := os.Stat(l.path); err != nil {
		return emptyUsageSnapshot(l.sessionID)
	}
	db, err := l.connect()
	if err != nil {
		logger.Warn(tokenUsageLogComponent).Err(err).Msg("session token usage snapshot open failed")
		return emptyUsageSnapshot(l.sessionID)
	}
	defer db.Close()
	var tables int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table'
		AND name IN ('usage_events', 'usage_state')`).Scan(&tables); err != nil || tables < 2 {
		return emptyUsageSnapshot(l.sessionID)
	}
	var revision int
	if err := db.QueryRow(`SELECT revision FROM usage_state WHERE singleton = 1`).Scan(&revision); err != nil {
		revision = 0
	}
	totals := map[string]map[string]any{}
	for _, category := range usageCategories {
		var callsTotal, inputCalls, outputCalls int
		var inputSum, outputSum sql.NullInt64
		row := db.QueryRow(`SELECT COUNT(*), COUNT(input_tokens), SUM(input_tokens),
			COUNT(output_tokens), SUM(output_tokens)
			FROM usage_events WHERE category = ?`, category)
		if err := row.Scan(&callsTotal, &inputCalls, &inputSum, &outputCalls, &outputSum); err != nil {
			logger.Warn(tokenUsageLogComponent).Err(err).Msg("session token usage aggregate failed")
			return emptyUsageSnapshot(l.sessionID)
		}
		inputValue := nullableSum(inputSum, callsTotal)
		outputValue := nullableSum(outputSum, callsTotal)
		totals[category] = map[string]any{
			"input_tokens":  inputValue,
			"output_tokens": outputValue,
			"input_calls":   inputCalls,
			"output_calls":  outputCalls,
			"calls_total":   callsTotal,
		}
	}
	return map[string]any{
		"schema_version": 1,
		"revision":       revision,
		"session_id":     l.sessionID,
		"main":           totals["main"],
		"others":         totals["others"],
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// connect 打开库连接（isolation_level=None → Go database/sql 默认自动提交语义对齐）。
// Python: _connect (session_token_usage.py:59)
func (l *SessionTokenUsageLedger) connect() (*sql.DB, error) {
	db, err := sql.Open("sqlite3", l.path)
	if err != nil {
		return nil, err
	}
	if l.journalMode == "DELETE" {
		var actual string
		if err := db.QueryRow("PRAGMA journal_mode=DELETE").Scan(&actual); err != nil {
			db.Close()
			return nil, err
		}
		if strings.ToUpper(actual) != l.journalMode {
			db.Close()
			return nil, fmt.Errorf("could not select SQLite DELETE journal mode")
		}
	}
	return db, nil
}

// resolveSessionDirForUsage 解析会话目录并过白名单。
// Python: session_history.resolve_session_dir（经 common.ResolveSessionDir 同款两步防御）
func resolveSessionDirForUsage(sessionID string) (string, bool) {
	dir, exists, err := common.ResolveSessionDir(sessionID, GetSessionsDir())
	if err != nil {
		logger.Debug(tokenUsageLogComponent).Err(err).Msg("session directory rejected by usage whitelist")
		return "", false
	}
	return dir, exists
}

// normalizeTokenCount token 计数归一：非 int（含 *int）/ bool / 越界 → NULL（nil）。
// Python: _token_count (session_token_usage.py:15)——Go 调用方传 *int（用量
// 字段在 Go 侧是指针形态，nil=未上报），一并归一。
func normalizeTokenCount(value any) any {
	switch count := value.(type) {
	case int:
		if count < 0 || count > maxTokenCount {
			return nil
		}
		return count
	case *int:
		if count == nil || *count < 0 || *count > maxTokenCount {
			return nil
		}
		return *count
	}
	return nil
}

// nullableSum SUM 聚合结果语义：无行 → 0；有行但全 NULL → nil（Python 三元逻辑）。
// Python: _snapshot 内 input_tokens/output_tokens 三元表达式（session_token_usage.py:148-155）
func nullableSum(sum sql.NullInt64, callsTotal int) any {
	if sum.Valid {
		return int(sum.Int64)
	}
	if callsTotal == 0 {
		return 0
	}
	return nil
}

// emptyUsageSnapshot 空快照。
// Python: _empty_snapshot (session_token_usage.py:162)
func emptyUsageSnapshot(sessionID string) map[string]any {
	return map[string]any{
		"schema_version": 1,
		"revision":       0,
		"session_id":     sessionID,
		"main":           emptyUsageCategory(),
		"others":         emptyUsageCategory(),
	}
}

// emptyUsageCategory 空分类聚合。
func emptyUsageCategory() map[string]any {
	return map[string]any{
		"input_tokens":  nil,
		"output_tokens": nil,
		"input_calls":   0,
		"output_calls":  0,
		"calls_total":   0,
	}
}

// normalizeJournalMode 校验 SQLite journal 模式（仅 WAL/DELETE）。
// Python: sqlite_config.py:8 normalize_journal_mode
func normalizeJournalMode(value string) string {
	normalized := strings.ToUpper(strings.TrimSpace(value))
	if normalized != "WAL" && normalized != "DELETE" {
		panic("SQLite journal_mode must be WAL or DELETE")
	}
	return normalized
}

// workspaceSqliteJournalMode 读全局配置的 workspace_sqlite.journal_mode，缺省回落 WAL。
// Python: sqlite_config.py:14 workspace_sqlite_journal_mode + record 侧 `or "WAL"`
func workspaceSqliteJournalMode() string {
	cfg := hooks.GetGlobalConfigForScope()
	if cfg == nil {
		return "WAL"
	}
	raw, err := cfg.Raw()
	if err != nil {
		return "WAL"
	}
	settings, ok := raw["workspace_sqlite"].(map[string]any)
	if !ok {
		return "WAL"
	}
	mode, ok := settings["journal_mode"].(string)
	if !ok {
		return "WAL"
	}
	return normalizeJournalMode(mode)
}

// attrString 读归属字典字符串值（nil 安全）。
func attrString(values map[string]any, key string) string {
	v, _ := values[key].(string)
	return v
}

// attrInt 读归属字典整数值（bool 不计，对齐 Python isinstance(int) and not bool）。
func attrInt(values map[string]any, key string) (int, bool) {
	v, ok := values[key].(int)
	if !ok {
		return 0, false
	}
	return v, true
}
