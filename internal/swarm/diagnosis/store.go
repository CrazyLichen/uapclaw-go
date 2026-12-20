package diagnosis

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/google/uuid"
	common "github.com/uapclaw/uapclaw-go/internal/common"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
)

// logComponent 诊断子系统日志组件（jiuwenswarm server 侧）
const logComponent = logger.ComponentAgentServer

// DiagnosisDirectory 会话目录下的诊断记录目录名（Python store.py DIAGNOSIS_DIRECTORY）
const DiagnosisDirectory = "diagnosis"

const (
	// indexFile ordinal 索引文件名（Python store.py _INDEX_FILE）
	indexFile = "index.json"
	// readAttempts 读取重试上限（Python store.py _READ_ATTEMPTS）
	readAttempts = 5
	// readRetrySeconds 读取重试间隔秒（Python store.py _READ_RETRY_SECONDS）
	readRetrySeconds = 10 * time.Millisecond
	// replaceAttempts rename 重试上限（Python store.py _REPLACE_ATTEMPTS）
	replaceAttempts = 10
)

var (
	// idPattern 诊断 ID 形态（Python store.py _ID_PATTERN）
	idPattern = regexp.MustCompile(`^dg_[0-9a-f]{16}$`)
)

// ──────────────────────────── 结构体 ────────────────────────────

// DiagnosisStore 按会话分键的诊断记录文件系统存储器（Python store.py:63 DiagnosisStore）。
// 记录以原子写（临时文件+改名）落盘，崩溃不会留下半截记录；记录永不自动清理，由用户逐条删除。
type DiagnosisStore struct {
	// sessionsDirFunc 会话根目录工厂（可注入固定目录便于测试）
	sessionsDirFunc func() string
	// lock 同一进程内串行写锁（对齐 Python threading.Lock）
	lock sync.Mutex
}

// NewDiagnosisStore 构造存储器；sessionsDirFunc 为空时回退默认会话目录（Python __init__ store.py:66-78）
func NewDiagnosisStore(sessionsDirFunc func() string) *DiagnosisStore {
	if sessionsDirFunc == nil {
		sessionsDirFunc = defaultSessionsDir
	}
	return &DiagnosisStore{sessionsDirFunc: sessionsDirFunc}
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewDiagnosisID 生成一个全新的、文件名安全的诊断标识（Python store.py:42 new_diagnosis_id）
func NewDiagnosisID() string {
	return "dg_" + uuidHex(16)
}

// IsValidDiagnosisID 返回 value 是否为形态良好的诊断标识（Python store.py:47 is_valid_diagnosis_id）
func IsValidDiagnosisID(value string) bool {
	return idPattern.MatchString(value)
}

// UtcNowISO 返回当前 UTC 时间的 ISO-8601 毫秒精度 Z 后缀串（Python store.py:52 utc_now_iso）
func UtcNowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// defaultSessionsDir 默认会话根目录（Python store.py:57 _default_sessions_dir）
func defaultSessionsDir() string {
	return workspace.AgentSessionsDir()
}

// directory 会话的诊断记录目录；拒绝非法 session_id 与目录穿越（Python store.py:80-87）
func (s *DiagnosisStore) directory(sessionID string) (string, error) {
	if !common.IsValidSessionID(sessionID) {
		return "", fmt.Errorf("invalid session_id")
	}
	// Python Path.resolve() 对不存在的路径宽容（仅词法解析）；
	// EvalSymlinks 在根目录尚未创建时失败，回退为词法路径继续校验。
	root, evalErr := filepath.EvalSymlinks(s.sessionsDirFunc())
	if evalErr != nil {
		root = filepath.Clean(s.sessionsDirFunc())
	}
	dir, err := filepath.EvalSymlinks(filepath.Join(root, sessionID))
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	joined := filepath.Join(root, sessionID, DiagnosisDirectory)
	if dir == "" {
		// 目录尚不存在：只做词法层穿越校验
		if !withinRoot(root, filepath.Join(root, sessionID)) {
			return "", fmt.Errorf("session_id escapes the sessions directory")
		}
		return joined, nil
	}
	if !withinRoot(root, dir) {
		return "", fmt.Errorf("session_id escapes the sessions directory")
	}
	return joined, nil
}

// withinRoot 判断 candidate 是否位于 root 之下（对齐 Python root not in directory.parents 检查）
func withinRoot(root string, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return false
	}
	return rel != ".." && rel != "." && !filepath.IsAbs(rel) && !hasDotDotPrefix(rel)
}

// hasDotDotPrefix 相对路径是否以 .. 开头（穿越判定）
func hasDotDotPrefix(rel string) bool {
	return len(rel) >= 2 && rel[0] == '.' && rel[1] == '.' &&
		(len(rel) == 2 || rel[2] == filepath.Separator)
}

// recordPath 记录文件路径；拒绝非法 diagnosis_id（Python store.py:89-92）
func (s *DiagnosisStore) recordPath(sessionID string, diagnosisID string) (string, error) {
	if !IsValidDiagnosisID(diagnosisID) {
		return "", fmt.Errorf("invalid diagnosis_id")
	}
	dir, err := s.directory(sessionID)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, diagnosisID+".json"), nil
}

// atomicWrite 原子写：临时文件+改名，崩溃不留半截文件（Python store.py:94-115）。
// Windows 下读者持有文件时改名会失败，按 Python 语义在权限类错误上重试。
func (s *DiagnosisStore) atomicWrite(path string, payload string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	temporary := filepath.Join(filepath.Dir(path),
		fmt.Sprintf(".%s.%s.tmp", filepath.Base(path), uuid.New().String()[:8]))
	cleanup := true
	defer func() {
		if cleanup {
			if err := os.Remove(temporary); err != nil && !os.IsNotExist(err) {
				logger.Debug(logComponent).
					Str("path", temporary).
					Msg("[diagnosis] temporary file cleanup failed")
			}
		}
	}()
	if err := os.WriteFile(temporary, []byte(payload), 0o644); err != nil {
		return err
	}
	// Windows 下替换被读者打开的文件会得到权限错误；读者会在毫秒内释放。
	for attempt := 0; attempt < replaceAttempts; attempt++ {
		if err := os.Rename(temporary, path); err != nil {
			if isPermissionError(err) && attempt+1 < replaceAttempts {
				time.Sleep(readRetrySeconds)
				continue
			}
			return err
		}
		cleanup = false
		return nil
	}
	return fmt.Errorf("rename exhausted attempts: %s", path)
}

// uuidHex 取 uuid 去连字符后的前 n 位十六进制（等价 Python uuid4().hex[:n]）
func uuidHex(n int) string {
	return strings.ReplaceAll(uuid.New().String(), "-", "")[:n]
}

// isPermissionError 判断错误是否为权限类（对齐 Python PermissionError 捕获）
func isPermissionError(err error) bool {
	if os.IsPermission(err) {
		return true
	}
	// os.IsPermission 不识别裸实现 Permission() 的错误类型
	var p interface{ Permission() bool }
	return errors.As(err, &p) && p.Permission()
}

// allocateOrdinalUnlocked 无锁 ordinal 预留（Python store.py:117-130 主体）
func (s *DiagnosisStore) allocateOrdinalUnlocked(sessionID string) (int, error) {
	dir, err := s.directory(sessionID)
	if err != nil {
		return 0, err
	}
	indexPath := filepath.Join(dir, indexFile)
	nextOrdinal := 1
	data, readErr := os.ReadFile(indexPath)
	if readErr == nil {
		var payload map[string]any
		if jsonErr := json.Unmarshal(data, &payload); jsonErr == nil {
			if v, ok := payload["next_ordinal"].(float64); ok && int(v) >= 1 {
				nextOrdinal = int(v)
			}
		} else {
			// 索引损坏：按现存记录回推（Python except 分支 store.py:126-128）
			existing, listErr := s.listUnlocked(sessionID)
			if listErr == nil && len(existing) > 0 {
				nextOrdinal = existing[0].Ordinal + 1
			}
		}
	} else if len(data) == 0 {
		existing, listErr := s.listUnlocked(sessionID)
		if listErr == nil && len(existing) > 0 {
			nextOrdinal = existing[0].Ordinal + 1
		}
	}
	payload, _ := json.Marshal(map[string]int{"next_ordinal": nextOrdinal + 1})
	if err := s.atomicWrite(indexPath, string(payload)); err != nil {
		return 0, err
	}
	return nextOrdinal, nil
}

// read 单文件读取；缺失返回 nil-nil，不可读告警后返回 nil（Python store.py:148-164）
func (s *DiagnosisStore) read(path string) (*DiagnosisRecord, error) {
	// Windows 下与同一文件的改名重叠的读取会得到权限错误；下次重试看到新版本。
	for attempt := 0; attempt < readAttempts; attempt++ {
		data, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, nil
			}
			if isPermissionError(err) && attempt+1 < readAttempts {
				time.Sleep(readRetrySeconds)
				continue
			}
			break
		}
		record := &DiagnosisRecord{}
		if jsonErr := json.Unmarshal(data, record); jsonErr == nil {
			return record, nil
		}
		break
	}
	logger.Warn(logComponent).
		Str("path", path).
		Msg("[diagnosis] unreadable record skipped")
	return nil, nil
}

// listUnlocked 无锁列摘要；按 ordinal 新到旧排序（Python store.py:166-176）
func (s *DiagnosisStore) listUnlocked(sessionID string) ([]DiagnosisSummary, error) {
	dir, err := s.directory(sessionID)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []DiagnosisSummary{}, nil
		}
		return nil, err
	}
	summaries := []DiagnosisSummary{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !matchDiagnosisJSON(name) {
			continue
		}
		record, readErr := s.read(filepath.Join(dir, name))
		if readErr != nil {
			return nil, readErr
		}
		if record != nil {
			summaries = append(summaries, record.ToSummary())
		}
	}
	// 新到旧（ordinal 降序）
	for i := 1; i < len(summaries); i++ {
		for j := i; j > 0 && summaries[j].Ordinal > summaries[j-1].Ordinal; j-- {
			summaries[j], summaries[j-1] = summaries[j-1], summaries[j]
		}
	}
	return summaries, nil
}

// matchDiagnosisJSON 文件名是否为 dg_*.json（对齐 Python directory.glob("dg_*.json")）
func matchDiagnosisJSON(name string) bool {
	return len(name) > len("dg_.json") && name[:3] == "dg_" && filepath.Ext(name) == ".json"
}

// ──────────────────────────── 导出方法 ────────────────────────────

// AllocateOrdinal 预留下一个会话内 ordinal（1 起步、永不复用）（Python store.py:117 allocate_ordinal）
func (s *DiagnosisStore) AllocateOrdinal(sessionID string) (int, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	return s.allocateOrdinalUnlocked(sessionID)
}

// Save 原子持久化记录，覆盖早前版本（Python store.py:132 save）
func (s *DiagnosisStore) Save(record *DiagnosisRecord) error {
	path, err := s.recordPath(record.SessionID, record.DiagnosisID)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(record)
	if err != nil {
		return err
	}
	s.lock.Lock()
	defer s.lock.Unlock()
	return s.atomicWrite(path, string(payload))
}

// Load 返回一条记录；缺失或不可读返回 nil（Python store.py:139 load）
func (s *DiagnosisStore) Load(sessionID string, diagnosisID string) (*DiagnosisRecord, error) {
	path, err := s.recordPath(sessionID, diagnosisID)
	if err != nil {
		// Python except ValueError → None
		return nil, nil
	}
	return s.read(path)
}

// ListSummaries 返回一个会话的摘要，最新 ordinal 在前（Python store.py:178 list_summaries）
func (s *DiagnosisStore) ListSummaries(sessionID string) ([]DiagnosisSummary, error) {
	return s.listUnlocked(sessionID)
}

// Delete 删除一条记录；返回是否确有文件被移除（Python store.py:182 delete）
func (s *DiagnosisStore) Delete(sessionID string, diagnosisID string) (bool, error) {
	path, err := s.recordPath(sessionID, diagnosisID)
	if err != nil {
		return false, nil
	}
	s.lock.Lock()
	defer s.lock.Unlock()
	if err := os.Remove(path); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// MarkRunningInterrupted 重启后把所有 running 记录标记为 interrupted；
// 返回被改写的记录数（Python store.py:195 mark_running_interrupted）
func (s *DiagnosisStore) MarkRunningInterrupted() (int, error) {
	root := s.sessionsDirFunc()
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	changed := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(root, entry.Name(), DiagnosisDirectory)
		records, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, recordEntry := range records {
			name := recordEntry.Name()
			if recordEntry.IsDir() || !matchDiagnosisJSON(name) {
				continue
			}
			path := filepath.Join(dir, name)
			record, readErr := s.read(path)
			if readErr != nil {
				return changed, readErr
			}
			if record == nil || record.Status != DiagnosisStatusRunning {
				continue
			}
			now := UtcNowISO()
			record.Status = DiagnosisStatusInterrupted
			record.FinishedAt = &now
			for i := range record.Stages {
				if record.Stages[i].Status == StageStatusRunning {
					record.Stages[i].Status = StageStatusFailed
				}
			}
			payload, marshalErr := json.Marshal(record)
			if marshalErr != nil {
				return changed, marshalErr
			}
			s.lock.Lock()
			writeErr := s.atomicWrite(path, string(payload))
			s.lock.Unlock()
			if writeErr != nil {
				return changed, writeErr
			}
			changed++
		}
	}
	return changed, nil
}

// rootForTest 测试辅助：暴露会话根目录（生产代码不使用）
func (s *DiagnosisStore) rootForTest() string {
	return s.sessionsDirFunc()
}
