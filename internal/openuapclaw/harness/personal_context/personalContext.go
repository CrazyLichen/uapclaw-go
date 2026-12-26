// PersonalContext Core 编排单例：run 生命周期 / 工厂表 / 游标原子 JSON / 状态投影。
// 对应 Python 代码：openjiuwen/harness/personal_context/personal_context.py（一比一移植；
// 授权链 :515-806/:1744 随挂账①延后 24.3b，_cancel_authorization 结构保留）。
package personal_context

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/embedding"
)

// ──────────────────────────── 常量 ────────────────────────────

// PersonalContext 内嵌 personal-context 运行时的 Core 聚合。
// Python: personal_context.py:397 PersonalContext
type PersonalContext struct {
	home  string
	state string

	stateMu     sync.Mutex
	stateLockMu sync.Mutex

	activationTaskDone chan struct{}
	activationTaskErr  error
	activationStarted  bool

	authorizationLock      sync.Mutex
	authorizationTask      *authorizationTask
	authorizationChallenge map[string]any
	authorizationError     string
	authorizationErrorStep string

	config          *PersonalContextConfig
	embeddingConfig any
	lastError       map[string]any

	pipelineQueue     *PipelineQueue
	pipelineService   *ContextPipelineService
	pipelineFactory   ContextFetchServiceFactory
	pipelineEmbedding PipelineEmbedding

	fetchMu                  sync.Mutex
	fetchTasks               map[string]*fetchSchedulerTask
	fetchStopEvents          map[string]*stopEvent
	fetchProviders           map[string]ContextFetchService
	manualFetchTasks         map[string]*fetchSchedulerTask
	activeFetchRunTasks      map[string]*fetchSchedulerTask
	activeFetchRunStopEvents map[string]*stopEvent
	fetchRunning             map[string]struct{}
	fetchStates              map[string]string
	fetchErrors              map[string]string
	fetchRunProgress         map[string]map[string]any
	fetchRunHistory          map[string][]map[string]any
	fetchRunIdentity         map[string]map[string]any
	fetchRunProfile          map[string]string
	fetchRunResults          map[string]map[string]any
	fetchStopPhases          map[string]string
	invalidatedFetchRuns     map[pipelineRunKey]struct{}

	// embeddingModelName/BaseURL/APIKey Host 持有的内存嵌入配置（停止态可变）。
	embeddingModelName string
	embeddingBaseURL   string
	embeddingAPIKey    string

	// queryExecutor 查询执行器（Python self._query_executor，personal_context.py:446）
	queryExecutor     *queryExecutor
	queryExecutorOnce sync.Once

	// providerFactories 工厂表。
	// Python: personal_context.py:83-92 _PROVIDER_TYPES（D-24.3a-1 已销账：
	// 24.3b 批3 终闭合——8 源工厂经 Host 构造注入，装配/测试亦可经
	// RegisterFetchProviderFactory 注册）。
	providerFactories map[string]ContextFetchServiceFactory
}

// fetchSchedulerTask 一次 fetch 任务载体（asyncio.Task → goroutine + 完成态）。
// Python asyncio.Task 可被多个 awaiter 等待；Go 一次性 chan 会被首个读取者
// 消费（manual 包装 vs StopFetchRun 竞争），改为互斥保护的可广播完成态。
type fetchSchedulerTask struct {
	cancel  context.CancelFunc
	mu      sync.Mutex
	cond    *sync.Cond
	settled bool
	result  error
}

// stopEvent 停止事件（asyncio.Event → channel + flag）。
type stopEvent struct {
	mu   sync.Mutex
	flag bool
	ch   chan struct{}
}

// queryExecutor 查询执行器：2-slot 有界并发 + 可关停。
// Python: personal_context.py:446 _query_executor（ThreadPoolExecutor max_workers=2）。
// Python 以 run_in_executor 把阻塞磁盘读挪出事件循环；Go 侧 runQuery 在独立
// goroutine 占 slot 执行，调用方 await 结果 chan（结构对齐 asyncio 用法）。
type queryExecutor struct {
	slots chan struct{}
	done  chan struct{}
	wg    sync.WaitGroup
}

// ──────────────────────────── 常量 ────────────────────────────
// Core 运行时常量。Python: personal_context.py:71-81
const (
	coreQueueCapacity                  = 8
	corePipelineCancelGrace            = 5.0 * time.Second
	coreStopFinalizeTimeout            = 60.0 * time.Second
	coreCursorSchemaVersion            = 1
	coreMaxCursorBytes                 = 512 * 1024
	coreAuthorizationFailed            = "Feishu authorization failed"
	coreAuthorizationStatusUnavailable = "Feishu authorization status is unavailable"
	coreConfigInitStep                 = "config_init"
	coreDeviceAuthorizationStep        = "device_authorization"
	coreConfigInitTimeout              = 30.0 * 60.0 * time.Second
	coreRunHistoryMaxRecords           = 5
	coreRunHistoryMaxBytes             = 128 * 1024
)

// ──────────────────────────── 全局变量 ────────────────────────────
// runHistoryHexPattern run_id 十六进制形态。
// Python: personal_context.py:1979 re.fullmatch(r"[a-f0-9]{32}", ...)
var runHistoryHexPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

// errTimeout 停止终结超时哨兵（Python asyncio.TimeoutError 等价）。
var errTimeout = fmt.Errorf("fetch stop finalization timed out")

// errStopRequested 停止事件置位后的静默返回哨兵。
var errStopRequested = fmt.Errorf("stop requested")

// submitBatch 提交一个批次到 pipeline。
// Python: personal_context.py:2524 _submit_batch
func (p *PersonalContext) submitBatch(serviceID string, runID string, batch *FetchBatch,
	enqueued *bool) error {
	return p.submitPipelineEvent("batch", serviceID, runID, batch, enqueued)
}

// finishPipelineRun 提交 finish 事件并等待完成。
// Python: personal_context.py:2534 _finish_pipeline_run
func (p *PersonalContext) finishPipelineRun(serviceID string, runID string) error {
	return p.submitPipelineEvent("finish", serviceID, runID, nil, nil)
}

// retainPipelineRun 提交 retain 事件并等待完成。
// Python: personal_context.py:2537 _retain_pipeline_run
func (p *PersonalContext) retainPipelineRun(serviceID string, runID string) error {
	return p.submitPipelineEvent("retain", serviceID, runID, nil, nil)
}

// cancelPipelineRun 取消 pipeline 中对应 run。
// Python: personal_context.py:2540 _cancel_pipeline_run
func (p *PersonalContext) cancelPipelineRun(ctx context.Context, serviceID string, runID string) error {
	pipeline := p.pipelineService
	if pipeline != nil {
		return pipeline.CancelRun(ctx, serviceID, runID)
	}
	return nil
}

// abortPipelineRun 提交 abort 事件并等待完成。
// Python: personal_context.py:2545 _abort_pipeline_run
func (p *PersonalContext) abortPipelineRun(serviceID string, runID string) error {
	return p.submitPipelineEvent("abort", serviceID, runID, nil, nil)
}

// rollbackPipelineRun 提交 rollback 事件并等待完成。
// Python: personal_context.py:2548 _rollback_pipeline_run
func (p *PersonalContext) rollbackPipelineRun(serviceID string, runID string) error {
	return p.submitPipelineEvent("rollback", serviceID, runID, nil, nil)
}

// submitPipelineEvent 提交 pipeline 事件并等待完成。
// Python: personal_context.py:2551 _submit_pipeline_event
func (p *PersonalContext) submitPipelineEvent(tag string, serviceID string, runID string,
	payload *FetchBatch, enqueued *bool) error {
	completion := make(chan error, 1)
	// typed-nil 陷阱：nil *FetchBatch 直接赋值会让 Payload 接口非 nil。
	var payloadAny any
	if payload != nil {
		payloadAny = payload
	}
	item := &PipelineQueueItem{Tag: tag, ServiceID: serviceID, RunID: runID, Payload: payloadAny, Done: completion}
	p.pipelineQueue.Put(item)
	if enqueued != nil {
		*enqueued = true
	}
	// Python asyncio.shield(completion)：完成通道由消费者 close/携错。
	return <-completion
}

// RemoveFetchCursor 移除一个游标并返回其原始字节（Host 回滚用）。
// Python: personal_context.py:2572 remove_fetch_cursor
func (p *PersonalContext) RemoveFetchCursor(serviceID string) ([]byte, error) {
	safeID, err := safeServiceID(serviceID)
	if err != nil {
		return nil, err
	}
	segment, segmentErr := ServiceStorageSegment(safeID)
	if segmentErr != nil {
		return nil, segmentErr
	}
	path := filepath.Join(p.home, "state", "cursors", segment+".json")
	if err := assertNoSymlinkChain(path); err != nil {
		return nil, err
	}
	handle, openErr := os.Open(path)
	if openErr != nil {
		if os.IsNotExist(openErr) {
			return nil, nil
		}
		return nil, fileError("cursor removal failed", openErr)
	}
	openedInfo, statErr := handle.Stat()
	if statErr != nil || openedInfo.Mode()&os.ModeSymlink != 0 || openedInfo.IsDir() {
		_ = handle.Close()
		if statErr != nil {
			return nil, fileError("cursor removal failed", statErr)
		}
		return nil, fileError("cursor path is not a file", nil)
	}
	payload := make([]byte, 0, coreMaxCursorBytes+1)
	buffer := make([]byte, 64*1024)
	for len(payload) <= coreMaxCursorBytes {
		read, readErr := handle.Read(buffer)
		payload = append(payload, buffer[:read]...)
		if readErr != nil {
			break
		}
	}
	_ = handle.Close()
	if len(payload) > coreMaxCursorBytes {
		return nil, fileError("cursor file is too large", nil)
	}
	if err := assertNoSymlinkChain(path); err != nil {
		return nil, err
	}
	currentInfo, statErr := os.Lstat(path)
	if statErr != nil {
		return nil, fileError("cursor removal failed", statErr)
	}
	if currentInfo.Mode()&os.ModeSymlink != 0 || currentInfo.IsDir() {
		return nil, fileError("cursor path is not a file", nil)
	}
	if !os.SameFile(openedInfo, currentInfo) {
		return nil, fileError("cursor file changed during removal", nil)
	}
	if err := os.Remove(path); err != nil {
		return nil, fileError("cursor removal failed", err)
	}
	return payload, nil
}

// deleteFetchCursorWithoutBackup 无备份删除游标。
// Python: personal_context.py:2606 _delete_fetch_cursor_without_backup
func (p *PersonalContext) deleteFetchCursorWithoutBackup(serviceID string) error {
	safeID, err := safeServiceID(serviceID)
	if err != nil {
		return err
	}
	segment, segmentErr := ServiceStorageSegment(safeID)
	if segmentErr != nil {
		return segmentErr
	}
	path := filepath.Join(p.home, "state", "cursors", segment+".json")
	if err := assertNoSymlinkChain(path); err != nil {
		return err
	}
	initialInfo, statErr := os.Lstat(path)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return nil
		}
		return fileError("cursor deletion failed", statErr)
	}
	if initialInfo.Mode()&os.ModeSymlink != 0 || initialInfo.IsDir() {
		return fileError("cursor path is not a file", nil)
	}
	handle, openErr := os.Open(path)
	if openErr != nil {
		return fileError("cursor deletion failed", openErr)
	}
	openedInfo, statErr := handle.Stat()
	_ = handle.Close()
	if statErr != nil {
		return fileError("cursor deletion failed", statErr)
	}
	if openedInfo.Mode()&os.ModeSymlink != 0 || openedInfo.IsDir() {
		return fileError("cursor path is not a file", nil)
	}
	if !os.SameFile(initialInfo, openedInfo) {
		return fileError("cursor file changed during deletion", nil)
	}
	if err := assertNoSymlinkChain(path); err != nil {
		return err
	}
	currentInfo, statErr := os.Lstat(path)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return nil
		}
		return fileError("cursor deletion failed", statErr)
	}
	if !os.SameFile(initialInfo, currentInfo) {
		return fileError("cursor file changed during deletion", nil)
	}
	if err := os.Remove(path); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fileError("cursor deletion failed", err)
	}
	return nil
}

// RestoreFetchCursor 原子恢复当前 Host 事务移除的游标字节。
// Python: personal_context.py:2641 restore_fetch_cursor
func (p *PersonalContext) RestoreFetchCursor(serviceID string, payload []byte) error {
	safeID, err := safeServiceID(serviceID)
	if err != nil {
		return err
	}
	if payload == nil {
		return p.deleteFetchCursorWithoutBackup(safeID)
	}
	segment, segmentErr := ServiceStorageSegment(safeID)
	if segmentErr != nil {
		return segmentErr
	}
	path := filepath.Join(p.home, "state", "cursors", segment+".json")
	if err := assertNoSymlinkChain(path); err != nil {
		return err
	}
	if len(payload) > coreMaxCursorBytes {
		return fileError("cursor restore payload is too large", nil)
	}
	if info, statErr := os.Lstat(path); statErr == nil && info.IsDir() {
		return fileError("cursor path is not a file", nil)
	}
	if mkdirErr := os.MkdirAll(filepath.Dir(path), 0o755); mkdirErr != nil {
		return fileError("cursor restore failed", mkdirErr)
	}
	if err := assertNoSymlinkChain(path); err != nil {
		return err
	}
	tempFile, createErr := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".")
	if createErr != nil {
		return fileError("cursor restore failed", createErr)
	}
	temporary := tempFile.Name()
	defer func() { _ = os.Remove(temporary) }()
	if _, writeErr := tempFile.Write(payload); writeErr != nil {
		_ = tempFile.Close()
		return fileError("cursor restore failed", writeErr)
	}
	if syncErr := tempFile.Sync(); syncErr != nil {
		_ = tempFile.Close()
		return fileError("cursor restore failed", syncErr)
	}
	if closeErr := tempFile.Close(); closeErr != nil {
		return fileError("cursor restore failed", closeErr)
	}
	if replaceErr := os.Rename(temporary, path); replaceErr != nil {
		return fileError("cursor restore failed", replaceErr)
	}
	return nil
}

// readCursor 读取一个服务的游标。
// Python: personal_context.py:2681 _read_cursor
func (p *PersonalContext) readCursor(serviceID string) map[string]any {
	config := p.serviceConfig(serviceID)
	if config == nil {
		return nil
	}
	cursor, err := p.readCursorForConfig(config)
	if err != nil {
		return nil
	}
	return cursor
}

// readCursorForConfig 按配置读取游标。
// Python: personal_context.py:2686 _read_cursor_for_config
func (p *PersonalContext) readCursorForConfig(config *PersonalContextFetchServiceConfig) (map[string]any, error) {
	safeID, err := safeServiceID(config.ServiceID)
	if err != nil {
		return nil, err
	}
	segment, segmentErr := ServiceStorageSegment(safeID)
	if segmentErr != nil {
		return nil, segmentErr
	}
	path := filepath.Join(p.home, "state", "cursors", segment+".json")
	if err := assertNoSymlinkChain(path); err != nil {
		return nil, err
	}
	if !pipelinePathExists(path) {
		return nil, nil
	}
	raw, readErr := os.ReadFile(path)
	if readErr != nil {
		return nil, fileError("cursor file is invalid", readErr)
	}
	if len(raw) > coreMaxCursorBytes {
		return nil, fileError("cursor file is invalid", errTimeout)
	}
	var data map[string]any
	if jsonErr := json.Unmarshal(raw, &data); jsonErr != nil {
		return nil, fileError("cursor file is invalid", jsonErr)
	}
	if data == nil {
		return nil, fileError("cursor file is invalid", nil)
	}
	schemaVersion, _ := data["schema_version"].(float64)
	if schemaVersion != float64(coreCursorSchemaVersion) {
		return nil, fileError("cursor schema is unsupported", nil)
	}
	if service, _ := data["service_id"].(string); service != safeID {
		return nil, fileError("cursor service identity does not match configuration", nil)
	}
	if provider, _ := data["provider"].(string); provider != config.Provider {
		return nil, fileError("cursor service identity does not match configuration", nil)
	}
	fingerprint, _ := data["source_fingerprint"].(string)
	expectedFingerprint, fingerprintErr := sourceFingerprint(config)
	if fingerprintErr != nil {
		return nil, fingerprintErr
	}
	if fingerprint != expectedFingerprint {
		return nil, nil
	}
	cursorValue, present := data["cursor"]
	if cursorValue == nil || !present {
		return nil, nil
	}
	cursor, isMapping := cursorValue.(map[string]any)
	if !isMapping {
		return nil, fileError("cursor payload must be an object or null", nil)
	}
	return cursor, nil
}

// serializeCursor 序列化游标（compact + 身份信封）。
// Python: personal_context.py:2717 _serialize_cursor
func (p *PersonalContext) serializeCursor(serviceID string, cursor map[string]any) (map[string]any, []byte, error) {
	safeID, err := safeServiceID(serviceID)
	if err != nil {
		return nil, nil, err
	}
	config := p.serviceConfig(safeID)
	if config == nil {
		return nil, nil, stateError("unknown fetch service")
	}
	var cursorPayload any
	if cursor != nil {
		compacted, compactErr := CompactCursor(cursor, 512*1024, 384*1024)
		if compactErr != nil {
			return nil, nil, fileError("cursor payload cannot be compacted safely", compactErr)
		}
		cursorPayload = compacted
	}
	fingerprint, fingerprintErr := sourceFingerprint(config)
	if fingerprintErr != nil {
		return nil, nil, fingerprintErr
	}
	data := map[string]any{
		"schema_version":     coreCursorSchemaVersion,
		"service_id":         safeID,
		"provider":           config.Provider,
		"source_fingerprint": fingerprint,
		"cursor":             cursorPayload,
		"committed_at":       utcNow(),
	}
	encoded, marshalErr := marshalCompactSorted(data)
	if marshalErr != nil {
		return nil, nil, fileError("cursor payload is not JSON serializable", marshalErr)
	}
	if len(encoded) > coreMaxCursorBytes {
		return nil, nil, fileError("cursor payload is too large", nil)
	}
	if cursorPayload == nil {
		return nil, encoded, nil
	}
	typed, isMapping := cursorPayload.(map[string]any)
	if !isMapping {
		return nil, encoded, nil
	}
	return typed, encoded, nil
}

// writeCursor 原子写游标。
// Python: personal_context.py:2749 _write_cursor
func (p *PersonalContext) writeCursor(serviceID string, cursor map[string]any) error {
	safeID, err := safeServiceID(serviceID)
	if err != nil {
		return err
	}
	_, encoded, serializeErr := p.serializeCursor(safeID, cursor)
	if serializeErr != nil {
		return serializeErr
	}
	segment, segmentErr := ServiceStorageSegment(safeID)
	if segmentErr != nil {
		return segmentErr
	}
	path := filepath.Join(p.home, "state", "cursors", segment+".json")
	if err := assertNoSymlinkChain(path); err != nil {
		return err
	}
	if mkdirErr := os.MkdirAll(filepath.Dir(path), 0o755); mkdirErr != nil {
		return fileError("cursor write failed", mkdirErr)
	}
	tempFile, createErr := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".")
	if createErr != nil {
		return fileError("cursor write failed", createErr)
	}
	temporary := tempFile.Name()
	defer func() { _ = os.Remove(temporary) }()
	if _, writeErr := tempFile.Write(encoded); writeErr != nil {
		_ = tempFile.Close()
		return fileError("cursor write failed", writeErr)
	}
	if syncErr := tempFile.Sync(); syncErr != nil {
		_ = tempFile.Close()
		return fileError("cursor write failed", syncErr)
	}
	if closeErr := tempFile.Close(); closeErr != nil {
		return fileError("cursor write failed", closeErr)
	}
	if replaceErr := os.Rename(temporary, path); replaceErr != nil {
		return fileError("cursor write failed", replaceErr)
	}
	return nil
}

// serviceConfig 查找服务配置。
// Python: personal_context.py:2773 _service_config
func (p *PersonalContext) serviceConfig(serviceID string) *PersonalContextFetchServiceConfig {
	p.stateLockMu.Lock()
	config := p.config
	p.stateLockMu.Unlock()
	if config == nil {
		return nil
	}
	for index := range config.FetchServices {
		if config.FetchServices[index].ServiceID == serviceID {
			return &config.FetchServices[index]
		}
	}
	return nil
}

// SetEmbeddingConfiguration 停止态设置 Host 持有的内存嵌入配置。
// Python: personal_context.py:448 _set_embedding_configuration
// 偏差登记（spec D-24.3a-10）：Go 侧 APIEmbedding provider 构造随 24.3b retrieval
// 装配批落地；本批仅移植配置存储与状态守卫语义，激活时 embedding 恒 nil
// （pipeline 走 rules 回落，行为对齐 Python embedding_config=None）。
func (p *PersonalContext) SetEmbeddingConfiguration(modelName string, baseURL string, apiKey string) error {
	candidateSet := modelName != "" && baseURL != "" && apiKey != ""
	p.stateLockMu.Lock()
	defer p.stateLockMu.Unlock()
	if p.state == PersonalContextStateStarting || p.state == PersonalContextStateRunning ||
		p.state == PersonalContextStateStopping {
		changed := !p.embeddingConfiguredValuesMatch(modelName, baseURL, apiKey)
		if !changed {
			return nil
		}
		return stateError("embedding configuration can only change while stopped")
	}
	if candidateSet {
		p.embeddingModelName = modelName
		p.embeddingBaseURL = baseURL
		p.embeddingAPIKey = apiKey
	} else {
		p.embeddingModelName = ""
		p.embeddingBaseURL = ""
		p.embeddingAPIKey = ""
	}
	return nil
}

// embeddingConfiguredValuesMatch 已存嵌入配置与候选等值判定。
func (p *PersonalContext) embeddingConfiguredValuesMatch(modelName string, baseURL string, apiKey string) bool {
	if modelName == "" || baseURL == "" || apiKey == "" {
		return p.embeddingModelName == "" && p.embeddingBaseURL == "" && p.embeddingAPIKey == ""
	}
	return p.embeddingModelName == modelName && p.embeddingBaseURL == baseURL && p.embeddingAPIKey == apiKey
}

// AppendFetchServiceConfig 追加一个已校验服务而不重启无关运行工作。
// Python: personal_context.py:1053 _append_fetch_service_config
func (p *PersonalContext) AppendFetchServiceConfig(service *PersonalContextFetchServiceConfig) error {
	if service == nil {
		return stateError("service must be PersonalContextFetchServiceConfig")
	}
	safeID, err := safeServiceID(service.ServiceID)
	if err != nil {
		return err
	}
	var history []map[string]any
	historyErr := <-p.RunQuery(func() error {
		var err error
		history, err = p.readRunHistory(safeID)
		return err
	})
	if historyErr != nil {
		return historyErr
	}
	var cursor map[string]any
	cursorErr := <-p.RunQuery(func() error {
		var err error
		cursor, err = p.readCursorForConfig(service)
		return err
	})
	if cursorErr != nil {
		return cursorErr
	}
	quarantinedItems, itemErrors := QuarantinedCandidateDiagnostics(cursor)
	p.stateLockMu.Lock()
	config := p.config
	if config == nil {
		p.stateLockMu.Unlock()
		return stateError("PersonalContext has not been configured")
	}
	for _, item := range config.FetchServices {
		if item.ServiceID == safeID {
			p.stateLockMu.Unlock()
			return stateError("fetch service already exists")
		}
	}
	updated := *config
	updated.FetchServices = append(append([]PersonalContextFetchServiceConfig{}, config.FetchServices...), *service)
	p.config = &updated
	p.fetchStates[safeID] = FetchStateStopped
	delete(p.fetchErrors, safeID)
	p.fetchRunProgress[safeID] = FetchRunStatus(safeID, "idle",
		0, 0, 0, quarantinedItems, itemErrors, quarantinedItems-len(itemErrors),
		nil, "processing", 0, false)
	p.fetchRunHistory[safeID] = history
	pipeline := p.pipelineService
	if pipeline != nil {
		pipeline.ReplaceConfiguration(&updated)
	}
	shouldStart := updated.CollectionEnabled && p.state == PersonalContextStateRunning && service.Enabled
	p.stateLockMu.Unlock()
	if shouldStart {
		return p.startFetchService(safeID)
	}
	return nil
}

// ReplaceFetchServiceCredentials 替换服务凭据与 provider 实例而不重启工作。
// Python: personal_context.py:1092 _replace_fetch_service_credentials
// 凭据半区（credentials 表单）随挂账①延后 24.3b；结构按配置等值语义移植。
func (p *PersonalContext) ReplaceFetchServiceCredentials(replacements []*PersonalContextFetchServiceConfig) error {
	if replacements == nil {
		return stateError("replacements must be fetch service configurations")
	}
	replacementByID := map[string]*PersonalContextFetchServiceConfig{}
	for _, item := range replacements {
		replacementByID[item.ServiceID] = item
	}
	if len(replacementByID) != len(replacements) {
		return stateError("replacement service IDs must be unique")
	}
	p.stateLockMu.Lock()
	config := p.config
	if config == nil {
		p.stateLockMu.Unlock()
		return stateError("PersonalContext has not been configured")
	}
	currentByID := map[string]*PersonalContextFetchServiceConfig{}
	for index := range config.FetchServices {
		currentByID[config.FetchServices[index].ServiceID] = &config.FetchServices[index]
	}
	for serviceID, replacement := range replacementByID {
		current, known := currentByID[serviceID]
		if !known {
			p.stateLockMu.Unlock()
			return stateError("unknown fetch service")
		}
		withoutCredentials := *current
		withoutCredentials.Credentials = replacement.Credentials
		if !serviceConfigsEqual(&withoutCredentials, replacement) {
			p.stateLockMu.Unlock()
			return stateError("only fetch service credentials may be replaced")
		}
	}
	replacementProviders := map[string]ContextFetchService{}
	for serviceID, replacement := range replacementByID {
		provider, providerErr := p.createFetchProvider(replacement)
		if providerErr != nil {
			p.stateLockMu.Unlock()
			return providerErr
		}
		replacementProviders[serviceID] = provider
	}
	updated := *config
	updated.FetchServices = make([]PersonalContextFetchServiceConfig, 0, len(config.FetchServices))
	for _, item := range config.FetchServices {
		if replacement, hasReplacement := replacementByID[item.ServiceID]; hasReplacement {
			updated.FetchServices = append(updated.FetchServices, *replacement)
		} else {
			updated.FetchServices = append(updated.FetchServices, item)
		}
	}
	p.fetchMu.Lock()
	pipeline := p.pipelineService
	if pipeline != nil {
		pipeline.ReplaceConfiguration(&updated)
	}
	p.config = &updated
	for serviceID, provider := range replacementProviders {
		if _, present := p.fetchProviders[serviceID]; present {
			p.fetchProviders[serviceID] = provider
		}
	}
	p.fetchMu.Unlock()
	p.stateLockMu.Unlock()
	return nil
}

// RemoveFetchServiceConfig 回滚新追加的服务而不重启运行时。
// Python: personal_context.py:1137 _remove_fetch_service_config
func (p *PersonalContext) RemoveFetchServiceConfig(serviceID string) error {
	safeID, err := safeServiceID(serviceID)
	if err != nil {
		return err
	}
	p.fetchMu.Lock()
	_, hasScheduled := p.fetchTasks[safeID]
	_, hasManual := p.manualFetchTasks[safeID]
	p.fetchMu.Unlock()
	if hasScheduled || hasManual {
		if stopErr := p.StopFetchService(context.Background(), safeID, 30*time.Second); stopErr != nil {
			return stopErr
		}
	}
	p.stateLockMu.Lock()
	config := p.config
	if config == nil {
		p.stateLockMu.Unlock()
		return stateError("PersonalContext has not been configured")
	}
	services := make([]PersonalContextFetchServiceConfig, 0, len(config.FetchServices))
	for _, item := range config.FetchServices {
		if item.ServiceID != safeID {
			services = append(services, item)
		}
	}
	if len(services) == len(config.FetchServices) {
		p.stateLockMu.Unlock()
		return nil
	}
	updated := *config
	updated.FetchServices = services
	p.config = &updated
	delete(p.fetchStates, safeID)
	delete(p.fetchErrors, safeID)
	delete(p.fetchRunProgress, safeID)
	delete(p.fetchRunHistory, safeID)
	delete(p.fetchRunIdentity, safeID)
	pipeline := p.pipelineService
	if pipeline != nil {
		pipeline.ReplaceConfiguration(&updated)
	}
	p.stateLockMu.Unlock()
	return nil
}

// UpdateFetchServiceConfig 更新单个服务的调度字段而不触碰无关服务。
// Python: personal_context.py:1161 _update_fetch_service_config
func (p *PersonalContext) UpdateFetchServiceConfig(service *PersonalContextFetchServiceConfig) error {
	if service == nil {
		return stateError("service must be PersonalContextFetchServiceConfig")
	}
	safeID, err := safeServiceID(service.ServiceID)
	if err != nil {
		return err
	}
	p.stateLockMu.Lock()
	config := p.config
	if config == nil {
		p.stateLockMu.Unlock()
		return stateError("PersonalContext has not been configured")
	}
	index := -1
	for candidate, item := range config.FetchServices {
		if item.ServiceID == safeID {
			index = candidate
			break
		}
	}
	if index < 0 {
		p.stateLockMu.Unlock()
		return stateError("unknown fetch service")
	}
	current := config.FetchServices[index]
	rescheduled := current
	rescheduled.IntervalSeconds = service.IntervalSeconds
	rescheduled.MaxItemsPerRun = service.MaxItemsPerRun
	rescheduled.Source = service.Source
	rescheduled.TimeRange = service.TimeRange
	if !serviceConfigsEqual(&rescheduled, service) {
		p.stateLockMu.Unlock()
		return stateError("only fetch service schedule fields may be updated")
	}
	sourceChanged := !sourcesEqual(current.Source, service.Source)
	intervalChanged := current.IntervalSeconds != service.IntervalSeconds
	services := append([]PersonalContextFetchServiceConfig{}, config.FetchServices...)
	services[index] = *service
	updated := *config
	updated.FetchServices = services
	var newProvider ContextFetchService
	if sourceChanged {
		created, createErr := p.createFetchProvider(service)
		if createErr != nil {
			p.stateLockMu.Unlock()
			return createErr
		}
		newProvider = created
	}
	p.fetchMu.Lock()
	pipeline := p.pipelineService
	if pipeline != nil {
		pipeline.ReplaceConfiguration(&updated)
	}
	p.config = &updated
	if newProvider != nil {
		if _, present := p.fetchProviders[safeID]; present {
			p.fetchProviders[safeID] = newProvider
		}
	}
	_, hasScheduled := p.fetchTasks[safeID]
	_, running := p.fetchRunning[safeID]
	shouldRestart := intervalChanged && p.state == PersonalContextStateRunning &&
		service.Enabled && hasScheduled && !running
	p.fetchMu.Unlock()
	p.stateLockMu.Unlock()
	if shouldRestart {
		if stopErr := p.StopFetchService(context.Background(), safeID, 30*time.Second); stopErr != nil {
			return stopErr
		}
		return p.startFetchService(safeID)
	}
	return nil
}

// ──────────────────────────── 导出函数 ────────────────────────────
// FetchRunStatus 构造一次 run 的进度快照。
// Python: personal_context.py:146 _fetch_run_status
func FetchRunStatus(serviceID string, runState string, totalItems int, completedItems int,
	failedItems int, quarantinedItems int, itemErrors []map[string]any, omittedItemErrors int,
	lastError *string, phase string, progressPercent int, hasProgressPercent bool) map[string]any {
	completedTerminal := runState == "succeeded" || runState == "partial_succeeded"
	allItemsFailed := runState == "failed" && lastError == nil && totalItems > 0 &&
		completedItems == 0 && failedItems == totalItems
	percent := 0
	switch {
	case hasProgressPercent:
		percent = progressPercent
		if percent > 100 {
			percent = 100
		}
		if percent < 0 {
			percent = 0
		}
	case completedTerminal || allItemsFailed:
		percent = 100
	case phase == "organizing":
		percent = 25
	case phase == "validating":
		percent = 90
	case phase == "committing":
		percent = 97
	case totalItems > 0:
		percent = 5 + minInt(15, (completedItems+failedItems)*15/totalItems)
	}
	copiedErrors := make([]map[string]any, 0, len(itemErrors))
	for _, item := range itemErrors {
		copiedErrors = append(copiedErrors, deepCopyMap(item))
	}
	var lastErrorValue any
	if lastError != nil {
		lastErrorValue = *lastError
	}
	return map[string]any{
		"service_id":          serviceID,
		"run_state":           runState,
		"progress_percent":    percent,
		"total_items":         totalItems,
		"completed_items":     completedItems,
		"failed_items":        failedItems,
		"quarantined_items":   quarantinedItems,
		"item_errors":         copiedErrors,
		"omitted_item_errors": omittedItemErrors,
		"last_error":          lastErrorValue,
	}
}

// TerminalFetchRunStatus 终态快照（保留最后一次真实阶段进度）。
// Python: personal_context.py:196 _terminal_fetch_run_status
func TerminalFetchRunStatus(serviceID string, current map[string]any, runState string,
	totalItems int, completedItems int, failedItems *int, quarantinedItems *int,
	itemErrors []map[string]any, hasItemErrors bool, omittedItemErrors *int,
	lastError *string) map[string]any {
	effectiveFailed := failedItems
	if effectiveFailed == nil {
		value, _ := current["failed_items"].(int)
		effectiveFailed = &value
	}
	effectiveQuarantined := quarantinedItems
	if effectiveQuarantined == nil {
		value, _ := current["quarantined_items"].(int)
		effectiveQuarantined = &value
	}
	effectiveErrors := itemErrors
	hasErrors := hasItemErrors
	if !hasErrors {
		if raw, ok := current["item_errors"].([]map[string]any); ok {
			effectiveErrors = raw
			hasErrors = true
		}
	}
	effectiveOmitted := omittedItemErrors
	if effectiveOmitted == nil {
		value, _ := current["omitted_item_errors"].(int)
		effectiveOmitted = &value
	}
	percent, hasPercent := 0, false
	if value, ok := current["progress_percent"].(int); ok {
		percent, hasPercent = value, true
	}
	var lastErrorValue *string
	if lastError != nil {
		lastErrorValue = lastError
	} else if raw, ok := current["last_error"].(string); ok && raw != "" {
		lastErrorValue = &raw
	}
	return FetchRunStatus(serviceID, runState, totalItems, completedItems,
		*effectiveFailed, *effectiveQuarantined, effectiveErrors, *effectiveOmitted,
		lastErrorValue, "processing", percent, hasPercent)
}

// RedactText 有界无凭据错误消息。
// Python: personal_context.py:118 _redact_text
func RedactText(value any, limit int) string {
	text := fmt.Sprintf("%v", value)
	text = strings.ReplaceAll(text, "\r", " ")
	text = strings.ReplaceAll(text, "\n", " ")
	if strings.Contains(text, "://") {
		tokenPattern := regexp.MustCompile(`(?i)https?://[^\s]+`)
		for _, token := range tokenPattern.FindAllString(text, -1) {
			trimmed := strings.TrimRight(token, ".,;")
			parsed := parseURLSafe(trimmed)
			if parsed != "" {
				text = strings.Replace(text, token, parsed, 1)
			}
		}
	}
	secretPattern := regexp.MustCompile(`(?i)(token|api[_ -]?key|password|secret|authorization|cookie|credential)\s*[:=]\s*[^,;\s]+`)
	text = secretPattern.ReplaceAllString(text, "$1=<redacted>")
	if len([]rune(text)) > limit {
		return string([]rune(text)[:limit])
	}
	return text
}

// DescribeError 非空脱敏错误描述。
// Python: personal_context.py:135 _describe_error
func DescribeError(value any) string {
	if baseErr, ok := value.(error); ok {
		text := RedactText(baseErr.Error(), 512)
		if text != "" {
			return text
		}
		return fmt.Sprintf("%T (no message)", value)
	}
	text := RedactText(value, 512)
	if text != "" {
		return text
	}
	return fmt.Sprintf("%T (no message)", value)
}

// NewStopEvent 创建停止事件。
func NewStopEvent() *stopEvent {
	return &stopEvent{ch: make(chan struct{})}
}

// Set 置位事件。
func (e *stopEvent) Set() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.flag {
		e.flag = true
		close(e.ch)
	}
}

// IsSet 是否置位。
func (e *stopEvent) IsSet() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.flag
}

// Wait 等待置位。
func (e *stopEvent) Wait(ctx context.Context, timeout time.Duration) error {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-e.ch:
		return nil
	case <-timer.C:
		return errTimeout
	case <-ctx.Done():
		return ctx.Err()
	}
}

// NewPersonalContext 创建 Core 聚合单例。
// Python: personal_context.py:411 __init__
// providerFactories 为工厂表（对齐 Python _PROVIDER_TYPES；D-24.3a-1 已销账）。
// 偏差回收（spec 24.3b Task6）：pipelineEmbedding 构造参数删除——Python 在
// pipeline __init__ 内由 embedding_config 构造 APIEmbedding（context_pipeline.py:7614-7627），
// Go 对齐为 ActivateRuntime 链内构造。
func NewPersonalContext(home string, providerFactories map[string]ContextFetchServiceFactory) *PersonalContext {
	expanded := home
	if strings.HasPrefix(expanded, "~") {
		if userHome, homeErr := os.UserHomeDir(); homeErr == nil {
			expanded = filepath.Join(userHome, strings.TrimPrefix(strings.TrimPrefix(expanded, "~"), "/"))
		}
	}
	absolute, _ := filepath.Abs(expanded)
	if providerFactories == nil {
		providerFactories = map[string]ContextFetchServiceFactory{}
	}
	return &PersonalContext{
		home:                     absolute,
		state:                    PersonalContextStateCreated,
		pipelineQueue:            NewPipelineQueue(),
		fetchTasks:               map[string]*fetchSchedulerTask{},
		fetchStopEvents:          map[string]*stopEvent{},
		fetchProviders:           map[string]ContextFetchService{},
		manualFetchTasks:         map[string]*fetchSchedulerTask{},
		activeFetchRunTasks:      map[string]*fetchSchedulerTask{},
		activeFetchRunStopEvents: map[string]*stopEvent{},
		fetchRunning:             map[string]struct{}{},
		fetchStates:              map[string]string{},
		fetchErrors:              map[string]string{},
		fetchRunProgress:         map[string]map[string]any{},
		fetchRunHistory:          map[string][]map[string]any{},
		fetchRunIdentity:         map[string]map[string]any{},
		fetchRunProfile:          map[string]string{},
		fetchRunResults:          map[string]map[string]any{},
		fetchStopPhases:          map[string]string{},
		invalidatedFetchRuns:     map[pipelineRunKey]struct{}{},
		providerFactories:        providerFactories,
		queryExecutor:            newQueryExecutor(),
	}
}

// ──────────────────────────── 导出函数 ────────────────────────────

// RegisterFetchProviderFactory 注册 provider 工厂（对齐 Python
// personal_context.py:83-92 _PROVIDER_TYPES 注册语义；D-24.3a-1 已销账）。
func (p *PersonalContext) RegisterFetchProviderFactory(provider string, factory ContextFetchServiceFactory) {
	p.providerFactories[provider] = factory
}

// SetConfiguration 停止态下设置或替换完整配置。
// Python: personal_context.py:468 set_configuration
func (p *PersonalContext) SetConfiguration(config *PersonalContextConfig) error {
	if config == nil {
		return BuildError(StatusCodeContextProactiveConfigInvalid,
			exception.WithMsg("config must be PersonalContext.Config"))
	}
	p.stateLockMu.Lock()
	defer p.stateLockMu.Unlock()
	if p.state == PersonalContextStateStarting || p.state == PersonalContextStateRunning ||
		p.state == PersonalContextStateStopping || p.state == PersonalContextStateFailed {
		return stateError("PersonalContext must be stopped before configuration changes")
	}
	if configsEqual(p.config, config) {
		if p.state == PersonalContextStateCreated {
			p.state = PersonalContextStateConfigured
		}
		return nil
	}
	history := map[string][]map[string]any{}
	cursors := map[string]map[string]any{}
	for _, service := range config.FetchServices {
		records, readErr := p.readRunHistory(service.ServiceID)
		if readErr != nil {
			return readErr
		}
		history[service.ServiceID] = records
		cursor, cursorErr := p.readCursorForConfig(&service)
		if cursorErr != nil {
			return cursorErr
		}
		cursors[service.ServiceID] = cursor
	}
	p.cancelAuthorization(false)
	p.fetchRunHistory = history
	p.fetchRunIdentity = map[string]map[string]any{}
	p.config = config
	p.fetchStates = map[string]string{}
	p.fetchErrors = map[string]string{}
	p.fetchRunProgress = map[string]map[string]any{}
	for _, service := range config.FetchServices {
		p.fetchStates[service.ServiceID] = FetchStateStopped
		quarantinedItems, itemErrors := QuarantinedCandidateDiagnostics(cursors[service.ServiceID])
		p.fetchRunProgress[service.ServiceID] = FetchRunStatus(service.ServiceID, "idle",
			0, 0, 0, quarantinedItems, itemErrors, quarantinedItems-len(itemErrors),
			nil, "processing", 0, false)
	}
	p.fetchProviders = map[string]ContextFetchService{}
	p.fetchTasks = map[string]*fetchSchedulerTask{}
	p.fetchStopEvents = map[string]*stopEvent{}
	p.manualFetchTasks = map[string]*fetchSchedulerTask{}
	p.activeFetchRunTasks = map[string]*fetchSchedulerTask{}
	p.activeFetchRunStopEvents = map[string]*stopEvent{}
	p.fetchStopPhases = map[string]string{}
	p.fetchRunning = map[string]struct{}{}
	p.invalidatedFetchRuns = map[pipelineRunKey]struct{}{}
	p.lastError = nil
	p.state = PersonalContextStateConfigured
	return nil
}

// StatusForName 按状态名返回 PersonalContext 专属状态码（Host 错误翻译用）。
// Python: personal_context.py:406 _status_for_name
func StatusForName(name string) (string, int) {
	switch name {
	case "CONTEXT_PROACTIVE_CONFIG_INVALID":
		return name, StatusCodeContextProactiveConfigInvalid.Code()
	case "CONTEXT_PROACTIVE_STATE_INVALID":
		return name, StatusCodeContextProactiveStateInvalid.Code()
	case "CONTEXT_PROACTIVE_FILE_EXECUTION_ERROR":
		return name, StatusCodeContextProactiveFileExecutionError.Code()
	case "CONTEXT_PROACTIVE_FETCH_EXECUTION_ERROR":
		return name, StatusCodeContextProactiveFetchExecutionError.Code()
	case "CONTEXT_PROACTIVE_PIPELINE_EXECUTION_ERROR":
		return name, StatusCodeContextProactivePipelineExecutionError.Code()
	case "CONTEXT_PROACTIVE_PUBLISH_EXECUTION_ERROR":
		return name, StatusCodeContextProactivePublishExecutionError.Code()
	case "CONTEXT_PROACTIVE_RUNTIME_TIMEOUT":
		return name, StatusCodeContextProactiveRuntimeTimeout.Code()
	default:
		return "CONTEXT_PROACTIVE_CONFIG_INVALID", StatusCodeContextProactiveConfigInvalid.Code()
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// SafeServiceID 服务标识校验（失败上抛状态错误）。
// Python: personal_context.py:111 _safe_service_id
func safeServiceID(value string) (string, error) {
	validated, err := ValidateServiceID(value)
	if err != nil {
		return "", stateError(err.Error())
	}
	return validated, nil
}

// parseURLSafe 剥离 userinfo 与 query/fragment（保留 host/path）。
func parseURLSafe(raw string) string {
	// 简化解析：scheme://[userinfo@]host[:port]/path?query#fragment
	after := raw
	if index := strings.Index(after, "://"); index >= 0 {
		after = after[index+3:]
	} else {
		return raw
	}
	scheme := raw[:len(raw)-len(after)]
	authorityAndRest := after
	rest := ""
	if index := strings.IndexAny(authorityAndRest, "/?#"); index >= 0 {
		rest = authorityAndRest[index:]
		authorityAndRest = authorityAndRest[:index]
	}
	if atIndex := strings.LastIndex(authorityAndRest, "@"); atIndex >= 0 {
		authorityAndRest = authorityAndRest[atIndex+1:]
	}
	return scheme + authorityAndRest + rest
}

// CopyRunCandidates 校验并复制 provider 候选元组。
// Python: personal_context.py:269 _copy_run_candidates
func copyRunCandidates(value []map[string]any) ([]map[string]any, error) {
	if value == nil {
		return nil, fetchError("provider prepare_run must return a tuple")
	}
	requiredFields := []string{"stable_id", "revision_id", "candidate_time", "resource_lane", "locator"}
	var candidates []map[string]any
	for _, rawCandidate := range value {
		candidate := deepCopyMap(rawCandidate)
		for _, fieldName := range requiredFields {
			fieldValue, isString := candidate[fieldName].(string)
			if !isString || strings.TrimSpace(fieldValue) == "" {
				return nil, fetchError(fmt.Sprintf("provider candidate %s must be a non-empty string", fieldName))
			}
		}
		candidateTimeText, _ := candidate["candidate_time"].(string)
		parsed, parseErr := time.Parse(time.RFC3339, strings.Replace(candidateTimeText, "Z", "+00:00", 1))
		if parseErr != nil {
			return nil, fetchError("provider candidate_time must be RFC 3339")
		}
		// Python fromisoformat 无时区 → naive；Go RFC3339 恒有时区，缺省拒绝由
		// 无 Z/±hh:mm 输入解析失败承担。
		if parsed.Location() == time.UTC && !strings.HasSuffix(candidateTimeText, "Z") &&
			!strings.Contains(candidateTimeText, "+") && !strings.Contains(candidateTimeText[len(candidateTimeText)-6:], ":") {
			return nil, fetchError("provider candidate_time must include a timezone")
		}
		candidates = append(candidates, candidate)
	}
	return candidates, nil
}

// sourceFingerprint 来源配置指纹。
// Python: personal_context.py:298 _source_fingerprint
func sourceFingerprint(config *PersonalContextFetchServiceConfig) (string, error) {
	payload := map[string]any{"provider": config.Provider, "source": config.Source}
	encoded, err := marshalCompactSorted(payload)
	if err != nil {
		return "", fileError("source configuration is not JSON serializable", err)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

// utcNow UTC ISO 时间（+00:00 → Z）。
// Python: personal_context.py:318 _utc_now
func utcNow() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000000") + "Z"
}

// stateError 构造状态非法类专属错误。
// Python: personal_context.py:99 _state_error
func stateError(message string) error {
	return BuildError(StatusCodeContextProactiveStateInvalid, exception.WithMsg(message))
}

// fileError 构造文件执行类专属错误（有 cause 时挂接原始错误）。
// Python: personal_context.py:103 _file_error
func fileError(message string, cause error) error {
	if cause != nil {
		return BuildError(StatusCodeContextProactiveFileExecutionError,
			exception.WithMsg(message), exception.WithCause(cause))
	}
	return BuildError(StatusCodeContextProactiveFileExecutionError, exception.WithMsg(message))
}

// fetchError 构造抓取执行类专属错误。
// Python: personal_context.py:107 _fetch_error
func fetchError(message string) error {
	return BuildError(StatusCodeContextProactiveFetchExecutionError, exception.WithMsg(message))
}

// waitForFetchStop 在共享预算内等待 pipeline 取消与 run 终结。
// Python: personal_context.py:239 _wait_for_fetch_stop
func waitForFetchStop(ctx context.Context, task *fetchSchedulerTask,
	pipelineCancel func(ctx context.Context) error, serviceID string, runID string) error {
	deadline := time.Now().Add(coreStopFinalizeTimeout)
	if pipelineCancel != nil {
		cancelCtx, cancelCancel := context.WithTimeout(ctx, corePipelineCancelGrace)
		cancelErr := pipelineCancel(cancelCtx)
		cancelCancel()
		if cancelErr != nil && ctx.Err() == nil {
			logger.Warn(logger.ComponentAgentCore).
				Str("service_id", serviceID).
				Str("run_id", runID).
				Float64("grace_seconds", corePipelineCancelGrace.Seconds()).
				Msg("PersonalContext fetch run pipeline cancellation grace exceeded")
		}
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return errTimeout
	}
	timer := time.NewTimer(remaining)
	defer timer.Stop()
	waitCtx, waitCancel := context.WithCancel(ctx)
	defer waitCancel()
	deadlineTimer := time.AfterFunc(remaining, waitCancel)
	defer deadlineTimer.Stop()
	_, settled := task.wait(waitCtx)
	if !settled {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errTimeout
	}
	result, _ := task.wait(context.Background())
	return result
}

// newFetchSchedulerTask 创建未完结任务。
func newFetchSchedulerTask(cancel context.CancelFunc) *fetchSchedulerTask {
	task := &fetchSchedulerTask{cancel: cancel}
	task.cond = sync.NewCond(&task.mu)
	return task
}

// finish 登记完成结果并唤醒全部等待者。
func (t *fetchSchedulerTask) finish(err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.settled {
		return
	}
	t.settled = true
	t.result = err
	t.cond.Broadcast()
}

// wait 等待完结并返回 (结果, 是否已完结)。ctx 取消时返回 (ctx.Err(), false)。
func (t *fetchSchedulerTask) wait(ctx context.Context) (error, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for !t.settled {
		stopped := make(chan struct{})
		go func() {
			select {
			case <-ctx.Done():
				t.cond.Broadcast()
			case <-stopped:
			}
		}()
		t.cond.Wait()
		close(stopped)
		if err := ctx.Err(); err != nil {
			return err, false
		}
	}
	return t.result, true
}

// isSettled 是否已完结。
func (t *fetchSchedulerTask) isSettled() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.settled
}

// configsEqual 配置等值比较（Python __eq__ 等价：JSON 对拍）。
func configsEqual(left *PersonalContextConfig, right *PersonalContextConfig) bool {
	if left == nil || right == nil {
		return left == right
	}
	leftJSON, leftErr := json.Marshal(left)
	rightJSON, rightErr := json.Marshal(right)
	if leftErr != nil || rightErr != nil {
		return false
	}
	return string(leftJSON) == string(rightJSON)
}

// StartCollection 启用采集并启动 Pipeline 与服务调度器。
// Python: personal_context.py:523 start_collection
func (p *PersonalContext) StartCollection(ctx context.Context) error {
	p.stateLockMu.Lock()
	config := p.config
	if config == nil {
		p.stateLockMu.Unlock()
		return stateError("PersonalContext has not been configured")
	}
	if !config.CollectionEnabled {
		updated := *config
		updated.CollectionEnabled = true
		p.config = &updated
	}
	p.stateLockMu.Unlock()
	return p.ActivateRuntime(ctx)
}

// StopCollection 禁用采集并在停止 Pipeline 前取消每个活跃轮次。
// Python: personal_context.py:534 stop_collection
func (p *PersonalContext) StopCollection(ctx context.Context, timeout time.Duration) error {
	if timeout <= 0 {
		return BuildError(StatusCodeContextProactiveRuntimeTimeout,
			exception.WithMsg("timeout_seconds must be greater than zero"))
	}
	p.stateLockMu.Lock()
	config := p.config
	if config == nil {
		p.stateLockMu.Unlock()
		return stateError("PersonalContext has not been configured")
	}
	if config.CollectionEnabled {
		updated := *config
		updated.CollectionEnabled = false
		p.config = &updated
	}
	p.stateLockMu.Unlock()
	return p.deactivateRuntime(ctx, timeout, false, true)
}

// StartAgentUse 启用 Agent 消费但不启动采集工作。
// Python: personal_context.py:551 start_agent_use
func (p *PersonalContext) StartAgentUse() error {
	p.stateLockMu.Lock()
	defer p.stateLockMu.Unlock()
	config := p.config
	if config == nil {
		return stateError("PersonalContext has not been configured")
	}
	if !config.AgentUseEnabled {
		updated := *config
		updated.AgentUseEnabled = true
		p.config = &updated
	}
	return nil
}

// StopAgentUse 禁用 Agent 消费但不停止采集工作。
// Python: personal_context.py:561 stop_agent_use
func (p *PersonalContext) StopAgentUse() error {
	p.stateLockMu.Lock()
	defer p.stateLockMu.Unlock()
	config := p.config
	if config == nil {
		return stateError("PersonalContext has not been configured")
	}
	if config.AgentUseEnabled {
		updated := *config
		updated.AgentUseEnabled = false
		p.config = &updated
	}
	return nil
}

// GetGraph 构建 Context 图切片。
// Python: personal_context.py:818 get_graph
func (p *PersonalContext) GetGraph(ctx context.Context, rootID string, hasRoot bool, depth int) (map[string]any, error) {
	slice, err := buildContextSlice(p.contextRootPath(), rootID, depth, true)
	if err != nil {
		return nil, err
	}
	return graphSliceToAny(slice), nil
}

// GetTree 构建 Context 树。
// Python: personal_context.py:823 get_tree
func (p *PersonalContext) GetTree(ctx context.Context, rootID string, hasRoot bool, depth int) (map[string]any, error) {
	tree, err := BuildContextTree(p.contextRootPath(), rootID, depth)
	if err != nil {
		return nil, err
	}
	return graphSliceToAny(tree), nil
}

// SearchGraph 搜索 Context 图。
// Python: personal_context.py:828 search_graph
func (p *PersonalContext) SearchGraph(ctx context.Context, query string) (map[string]any, error) {
	results, err := SearchContextGraph(p.contextRootPath(), query)
	if err != nil {
		return nil, err
	}
	return searchResultsToAny(results), nil
}

// GetGraphPage 读取 Context 图页。
// Python: personal_context.py:835 get_graph_page
func (p *PersonalContext) GetGraphPage(ctx context.Context, nodeID string) (map[string]any, error) {
	page, err := ReadContextGraphPage(p.contextRootPath(), nodeID)
	if err != nil {
		return nil, err
	}
	return graphPageToAny(page), nil
}

// GetSource 读取源详情。
// Python: personal_context.py:840 get_source
func (p *PersonalContext) GetSource(ctx context.Context, sourceID string) (map[string]any, error) {
	detail, err := ReadSourceDetail(p.sourceMetaRootPath(), sourceID)
	if err != nil {
		return nil, err
	}
	result := map[string]any{}
	for key, value := range detail {
		result[key] = value
	}
	return result, nil
}

// contextRootPath home 内 context 派生路径。
func (p *PersonalContext) contextRootPath() string {
	return filepath.Join(p.home, "workspace", "context")
}

// sourceMetaRootPath home 内 source-meta 派生路径。
func (p *PersonalContext) sourceMetaRootPath() string {
	return filepath.Join(p.home, "workspace", "source-meta")
}

// ActivateRuntime 启动唯一 Pipeline 与全部启用 provider 调度器。
// Python: personal_context.py:846 activate_runtime
func (p *PersonalContext) ActivateRuntime(ctx context.Context) error {
	p.stateLockMu.Lock()
	if p.config == nil {
		p.stateLockMu.Unlock()
		return stateError("PersonalContext has not been configured")
	}
	if !p.config.CollectionEnabled {
		// Host 通常不会为禁用配置调用 activate_runtime；误调用视为安全 no-op。
		p.stateLockMu.Unlock()
		return nil
	}
	if p.state == PersonalContextStateRunning {
		p.stateLockMu.Unlock()
		return nil
	}
	var activationDone chan struct{}
	if p.state == PersonalContextStateStarting && p.activationStarted {
		activationDone = p.activationTaskDone
	} else if p.state == PersonalContextStateConfigured || p.state == PersonalContextStateStopped ||
		p.state == PersonalContextStateFailed {
		p.state = PersonalContextStateStarting
		activationDone = make(chan struct{})
		p.activationTaskDone = activationDone
		p.activationStarted = true
		p.activationTaskErr = nil
		go func() {
			err := p.activateRuntimeImpl(context.Background())
			p.activationTaskErr = err
			close(activationDone)
		}()
	} else {
		message := fmt.Sprintf("cannot activate PersonalContext from %s", p.state)
		p.stateLockMu.Unlock()
		return stateError(message)
	}
	p.stateLockMu.Unlock()
	// Python asyncio.shield(task)：等待激活完成。
	select {
	case <-activationDone:
	case <-ctx.Done():
		return ctx.Err()
	}
	p.stateLockMu.Lock()
	defer p.stateLockMu.Unlock()
	if p.activationTaskDone == activationDone && p.activationStarted {
		if err := p.activationTaskErr; err != nil {
			p.activationStarted = false
			p.activationTaskDone = nil
			return err
		}
		p.activationStarted = false
		p.activationTaskDone = nil
	}
	return nil
}

// activateRuntimeImpl 激活实现（Pipeline + 调度器）。
// Python: personal_context.py:872 _activate_runtime_impl
func (p *PersonalContext) activateRuntimeImpl(ctx context.Context) error {
	p.stateLockMu.Lock()
	config := p.config
	p.stateLockMu.Unlock()
	if config == nil {
		return stateError("PersonalContext has not been configured")
	}
	var pipeline *ContextPipelineService
	reportPipelinePhase := func(serviceID string, runID string, phase string, progressPercent int) {
		p.fetchMu.Lock()
		defer p.fetchMu.Unlock()
		identity := p.fetchRunIdentity[serviceID]
		progress := p.fetchRunProgress[serviceID]
		isCurrentRun := identity != nil && identity["run_id"] == runID
		isRunning := progress != nil && progress["run_state"] == "running"
		if !isCurrentRun || !isRunning {
			return
		}
		// 进度单 run 内单调：档位回退重放更低的 organizing 里程碑时不得回拨。
		currentPercent, _ := progress["progress_percent"].(int)
		clampedPercent := progressPercent
		if currentPercent > clampedPercent {
			clampedPercent = currentPercent
		}
		totalItems, _ := progress["total_items"].(int)
		completedItems, _ := progress["completed_items"].(int)
		failedItems, _ := progress["failed_items"].(int)
		quarantinedItems, _ := progress["quarantined_items"].(int)
		itemErrors, _ := progress["item_errors"].([]map[string]any)
		omittedItemErrors, _ := progress["omitted_item_errors"].(int)
		p.fetchRunProgress[serviceID] = FetchRunStatus(serviceID, "running",
			totalItems, completedItems, failedItems, quarantinedItems,
			itemErrors, omittedItemErrors, nil, phase, clampedPercent, true)
	}
	reportPipelineProfile := func(serviceID string, runID string, profile string) {
		p.fetchMu.Lock()
		defer p.fetchMu.Unlock()
		identity := p.fetchRunIdentity[serviceID]
		if identity == nil || identity["run_id"] != runID {
			return
		}
		p.fetchRunProfile[serviceID] = profile
	}
	reportPipelineResult := func(serviceID string, runID string, result map[string]any) {
		p.fetchMu.Lock()
		defer p.fetchMu.Unlock()
		identity := p.fetchRunIdentity[serviceID]
		if identity != nil && identity["run_id"] == runID {
			p.fetchRunResults[serviceID] = deepCopyMap(result)
		}
	}
	defer func() {
		if err := recover(); err != nil {
			// 激活 goroutine 内 panic → 终结失败路径。
			p.cancelRuntimeAfterActivationFailure(pipeline)
		}
	}()
	// 停止后的运行时永不复用旧队列：上一个 pipeline 已在生命周期到达
	// STOPPED 前排空或失败全部项，新队列是新消费者唯一可见的队列。
	p.pipelineQueue = NewPipelineQueue()
	// embedding 构造（Python context_pipeline.py:7614-7627：embedding_config 非 None
	// 时构造 APIEmbedding(timeout=15, max_retries=1, max_batch_size=8, max_concurrent=2)；
	// 构造失败 → fallback 激活。Go 构造无 IO 恒成功，运行期失败由 pipeline
	// 的 embeddingFallbackActive 承担）。
	var embedder PipelineEmbedding
	if p.embeddingModelName != "" && p.embeddingBaseURL != "" && p.embeddingAPIKey != "" {
		// 窄接口适配（依赖倒置方向：Core 依赖 retrieval 能力，对齐规则 10.2 窄接口口径）
		embedder = &pipelineEmbeddingAdapter{
			inner: embedding.NewAPIEmbedding(embedding.EmbeddingConfig{
				ModelName: p.embeddingModelName,
				BaseURL:   p.embeddingBaseURL,
				APIKey:    p.embeddingAPIKey,
			},
				embedding.WithAPITimeout(15*time.Second),
				embedding.WithAPIMaxRetries(1),
				embedding.WithAPIMaxBatchSize(8),
				embedding.WithAPIMaxConcurrent(2)),
		}
		logger.Debug(logger.ComponentAgentCore).Msg("PersonalContext semantic embedding state=configured")
	}
	p.pipelineEmbedding = embedder
	pipeline = NewContextPipelineService(p.home, config, p.pipelineQueue, p.pipelineEmbedding,
		reportPipelinePhase, reportPipelineProfile, reportPipelineResult)
	if err := pipeline.Start(ctx); err != nil {
		p.cancelRuntimeAfterActivationFailure(pipeline)
		p.setLastError(stateError("PersonalContext runtime activation failed"), "activate_runtime")
		p.stateLockMu.Lock()
		p.state = PersonalContextStateFailed
		p.stateLockMu.Unlock()
		return err
	}
	p.pipelineService = pipeline
	if config.CollectionEnabled {
		for _, service := range config.FetchServices {
			if service.Enabled {
				if err := p.startFetchService(service.ServiceID); err != nil {
					p.cancelRuntimeAfterActivationFailure(pipeline)
					p.setLastError(err, "activate_runtime")
					p.stateLockMu.Lock()
					p.state = PersonalContextStateFailed
					p.stateLockMu.Unlock()
					return err
				}
			}
		}
	}
	p.stateLockMu.Lock()
	if p.state != PersonalContextStateStarting {
		p.stateLockMu.Unlock()
		err := stateError("PersonalContext activation was superseded")
		p.cancelRuntimeAfterActivationFailure(pipeline)
		p.setLastError(err, "activate_runtime")
		p.state = PersonalContextStateFailed
		return err
	}
	p.state = PersonalContextStateRunning
	p.stateLockMu.Unlock()
	return nil
}

// cancelRuntimeAfterActivationFailure 激活失败后取消运行时。
// Python: personal_context.py:957 _cancel_runtime_after_activation_failure
func (p *PersonalContext) cancelRuntimeAfterActivationFailure(pipeline *ContextPipelineService) {
	p.fetchMu.Lock()
	tasks := make([]*fetchSchedulerTask, 0, len(p.fetchTasks))
	for _, task := range p.fetchTasks {
		tasks = append(tasks, task)
	}
	for _, event := range p.fetchStopEvents {
		event.Set()
	}
	for _, task := range tasks {
		task.cancel()
	}
	p.fetchMu.Unlock()
	p.fetchMu.Lock()
	for serviceID, task := range p.fetchTasks {
		if task.isSettled() {
			delete(p.fetchTasks, serviceID)
			delete(p.fetchStopEvents, serviceID)
			delete(p.fetchProviders, serviceID)
			p.fetchStates[serviceID] = FetchStateStopped
		} else {
			p.fetchStates[serviceID] = FetchStateFailed
		}
	}
	p.fetchMu.Unlock()
	if pipeline != nil {
		_ = pipeline.Stop(context.Background(), 1*time.Second)
		pipelineRunning := pipeline.IsRunning()
		if !pipelineRunning {
			p.pipelineService = nil
		}
	}
}

// startFetchService 启动单个启用 provider 的调度器（不立即抓取）。
// Python: personal_context.py:984 start_fetch_service
func (p *PersonalContext) startFetchService(serviceID string) error {
	safeID, err := safeServiceID(serviceID)
	if err != nil {
		return err
	}
	p.fetchMu.Lock()
	defer p.fetchMu.Unlock()
	config := p.config
	if config == nil {
		return stateError("PersonalContext has not been configured")
	}
	if !config.CollectionEnabled {
		p.fetchStates[safeID] = FetchStateStopped
		return stateError("PersonalContext fetching is disabled")
	}
	if p.state != PersonalContextStateStarting && p.state != PersonalContextStateRunning {
		return stateError("PersonalContext runtime is not active")
	}
	var service *PersonalContextFetchServiceConfig
	for index := range config.FetchServices {
		if config.FetchServices[index].ServiceID == safeID {
			service = &config.FetchServices[index]
			break
		}
	}
	if service == nil {
		return stateError("unknown fetch service")
	}
	if !service.Enabled {
		p.fetchStates[safeID] = FetchStateStopped
		return stateError("fetch service is disabled")
	}
	if existing, present := p.fetchTasks[safeID]; present {
		if !existing.isSettled() {
			return nil
		}
	}
	p.fetchStates[safeID] = FetchStateStarting
	provider, providerErr := p.createFetchProvider(service)
	if providerErr != nil {
		p.fetchStates[safeID] = FetchStateFailed
		p.fetchErrors[safeID] = RedactText(providerErr, 512)
		return nil
	}
	stopEvent := NewStopEvent()
	schedulerCtx, cancel := context.WithCancel(context.Background())
	task := newFetchSchedulerTask(cancel)
	go func() {
		task.finish(p.runFetchService(schedulerCtx, safeID, stopEvent))
	}()
	p.fetchProviders[safeID] = provider
	p.fetchStopEvents[safeID] = stopEvent
	p.fetchTasks[safeID] = task
	p.fetchStates[safeID] = FetchStateRunning
	return nil
}

// SetFetchServiceEnabled 启停单个 fetch 服务。
// Python: personal_context.py:1025 set_fetch_service_enabled —— 完整热切换
// 链路依赖 stop_fetch_service 调度面，随本批结构移植。
func (p *PersonalContext) SetFetchServiceEnabled(serviceID string, enabled bool) error {
	p.stateLockMu.Lock()
	config := p.config
	if config == nil {
		p.stateLockMu.Unlock()
		return stateError("PersonalContext has not been configured")
	}
	found := false
	for index := range config.FetchServices {
		if config.FetchServices[index].ServiceID == serviceID {
			config.FetchServices[index].Enabled = enabled
			found = true
		}
	}
	p.stateLockMu.Unlock()
	if !found {
		return stateError("unknown fetch service")
	}
	return nil
}

// RunFetch 启动手动抓取轮次并在受理后返回。
// Python: personal_context.py:1217 run_fetch
func (p *PersonalContext) RunFetch(ctx context.Context, serviceID *string) (map[string]any, error) {
	p.stateLockMu.Lock()
	config := p.config
	if config == nil {
		p.stateLockMu.Unlock()
		return nil, stateError("PersonalContext has not been configured")
	}
	if !config.CollectionEnabled {
		p.stateLockMu.Unlock()
		return nil, stateError("PersonalContext is disabled")
	}
	p.stateLockMu.Unlock()
	if p.state != PersonalContextStateRunning {
		if err := p.ActivateRuntime(ctx); err != nil {
			return nil, err
		}
	}
	p.stateLockMu.Lock()
	config = p.config
	pipeline := p.pipelineService
	if config == nil {
		p.stateLockMu.Unlock()
		return nil, stateError("PersonalContext has not been configured")
	}
	if !config.CollectionEnabled {
		p.stateLockMu.Unlock()
		return nil, stateError("PersonalContext is disabled")
	}
	if p.state != PersonalContextStateRunning {
		p.stateLockMu.Unlock()
		return nil, stateError("PersonalContext runtime is not running")
	}
	pipelineRunning := false
	if pipeline != nil {
		pipelineRunning = pipeline.IsRunning()
	}
	if !pipelineRunning {
		p.stateLockMu.Unlock()
		return nil, stateError("PersonalContext pipeline is not running")
	}
	p.fetchMu.Lock()
	var targetIDs []string
	services := map[string]*PersonalContextFetchServiceConfig{}
	for index := range config.FetchServices {
		services[config.FetchServices[index].ServiceID] = &config.FetchServices[index]
	}
	if serviceID == nil {
		for _, item := range config.FetchServices {
			if item.Enabled {
				targetIDs = append(targetIDs, item.ServiceID)
			}
		}
		sort.Strings(targetIDs)
		if len(targetIDs) == 0 {
			p.fetchMu.Unlock()
			p.stateLockMu.Unlock()
			return nil, stateError("PersonalContext has no enabled fetch service")
		}
	} else {
		safeID, safeErr := safeServiceID(*serviceID)
		if safeErr != nil {
			p.fetchMu.Unlock()
			p.stateLockMu.Unlock()
			return nil, safeErr
		}
		if _, known := services[safeID]; !known {
			p.fetchMu.Unlock()
			p.stateLockMu.Unlock()
			return nil, stateError("unknown fetch service")
		}
		targetIDs = []string{safeID}
	}
	var busy []string
	for _, targetID := range targetIDs {
		if _, running := p.fetchRunning[targetID]; running {
			busy = append(busy, targetID)
		} else if p.fetchStates[targetID] == FetchStateStopping {
			busy = append(busy, targetID)
		}
	}
	if len(busy) > 0 {
		p.fetchMu.Unlock()
		p.stateLockMu.Unlock()
		return nil, stateError(fmt.Sprintf("fetch service is already running: %s", strings.Join(busy, ", ")))
	}
	providers := map[string]ContextFetchService{}
	for _, targetID := range targetIDs {
		provider, present := p.fetchProviders[targetID]
		if !present {
			created, createErr := p.createFetchProvider(services[targetID])
			if createErr != nil {
				p.fetchMu.Unlock()
				p.stateLockMu.Unlock()
				return nil, createErr
			}
			provider = created
		}
		providers[targetID] = provider
	}
	previousStates := map[string]string{}
	for _, targetID := range targetIDs {
		previousStates[targetID] = FetchStateStopped
		if state, known := p.fetchStates[targetID]; known {
			previousStates[targetID] = state
		}
	}
	type createdEntry struct {
		task    *fetchSchedulerTask
		runTask *fetchSchedulerTask
	}
	created := map[string]createdEntry{}
	for _, targetID := range targetIDs {
		runTask, runErr := p.startFetchRunTask(targetID, providers[targetID], "manual")
		if runErr != nil {
			for _, entry := range created {
				entry.task.cancel()
				entry.runTask.cancel()
			}
			for _, targetID := range targetIDs {
				delete(p.manualFetchTasks, targetID)
				if active, present := p.activeFetchRunTasks[targetID]; present {
					_ = active
					delete(p.activeFetchRunTasks, targetID)
					delete(p.activeFetchRunStopEvents, targetID)
				}
				delete(p.fetchRunning, targetID)
				delete(p.fetchRunIdentity, targetID)
				p.fetchStates[targetID] = previousStates[targetID]
			}
			p.fetchMu.Unlock()
			p.stateLockMu.Unlock()
			return nil, runErr
		}
		manualCtx, manualCancel := context.WithCancel(ctx)
		task := newFetchSchedulerTask(manualCancel)
		go func() {
			task.finish(p.runManualFetchOnce(manualCtx, targetID, runTask))
		}()
		p.manualFetchTasks[targetID] = task
		p.fetchStates[targetID] = FetchStateRunning
		created[targetID] = createdEntry{task, runTask}
	}
	p.fetchMu.Unlock()
	var runs []map[string]any
	for _, targetID := range targetIDs {
		identity := p.fetchRunIdentity[targetID]
		runID, _ := identity["run_id"].(string)
		runs = append(runs, map[string]any{"service_id": targetID, "run_id": runID})
	}
	p.stateLockMu.Unlock()
	return map[string]any{
		"state":       "accepted",
		"service_ids": targetIDs,
		"runs":        runs,
	}, nil
}

// graphSliceToAny 图切片转通用映射（经 JSON 往返归一字段）。
func graphSliceToAny(slice *GraphSlice) map[string]any {
	if slice == nil {
		return nil
	}
	encoded, err := json.Marshal(slice)
	if err != nil {
		return nil
	}
	var result map[string]any
	if jsonErr := json.Unmarshal(encoded, &result); jsonErr != nil {
		return nil
	}
	return result
}

// graphPageToAny 图页转通用映射（经 JSON 往返归一字段）。
func graphPageToAny(page *GraphPage) map[string]any {
	if page == nil {
		return nil
	}
	encoded, err := json.Marshal(page)
	if err != nil {
		return nil
	}
	var result map[string]any
	if jsonErr := json.Unmarshal(encoded, &result); jsonErr != nil {
		return nil
	}
	return result
}

// searchResultsToAny 搜索结果集转通用映射（包装 results 字段）。
func searchResultsToAny(results []SearchResult) map[string]any {
	encoded, err := json.Marshal(results)
	if err != nil {
		return nil
	}
	var decoded any
	if jsonErr := json.Unmarshal(encoded, &decoded); jsonErr != nil {
		return nil
	}
	return map[string]any{"results": decoded}
}

// ──────────────────────────── 导出函数 ────────────────────────────

// StopFetchRun 仅停止一个服务的活跃轮次并保留已完成批次。
// Python: personal_context.py:1307 stop_fetch_run
func (p *PersonalContext) StopFetchRun(ctx context.Context, serviceID string) error {
	safeID, err := safeServiceID(serviceID)
	if err != nil {
		return err
	}
	firstStopRequest := false
	var runID string
	hasRunID := false
	p.fetchMu.Lock()
	config := p.config
	knownService := false
	if config != nil {
		for _, item := range config.FetchServices {
			if item.ServiceID == safeID {
				knownService = true
				break
			}
		}
	}
	if config == nil || !knownService {
		p.fetchMu.Unlock()
		return stateError("unknown fetch service")
	}
	task, taskPresent := p.activeFetchRunTasks[safeID]
	if !taskPresent {
		p.fetchMu.Unlock()
		return nil
	}
	if task.isSettled() {
		delete(p.activeFetchRunTasks, safeID)
		delete(p.activeFetchRunStopEvents, safeID)
		p.fetchMu.Unlock()
		return nil
	}
	stopEvent := p.activeFetchRunStopEvents[safeID]
	progress := p.fetchRunProgress[safeID]
	if progress == nil {
		progress = map[string]any{}
	}
	runState, _ := progress["run_state"].(string)
	switch runState {
	case "succeeded", "partial_succeeded", "failed", "cancelled":
		p.fetchMu.Unlock()
		return nil
	}
	totalItems, _ := progress["total_items"].(int)
	completedItems, _ := progress["completed_items"].(int)
	failedItems, _ := progress["failed_items"].(int)
	quarantinedItems, _ := progress["quarantined_items"].(int)
	itemErrors, _ := progress["item_errors"].([]map[string]any)
	omittedItemErrors, _ := progress["omitted_item_errors"].(int)
	progressPercent, _ := progress["progress_percent"].(int)
	p.fetchRunProgress[safeID] = FetchRunStatus(safeID, "stopping",
		totalItems, completedItems, failedItems, quarantinedItems,
		itemErrors, omittedItemErrors, nil, "processing", progressPercent, true)
	p.fetchStates[safeID] = FetchStateStopping
	if !stopEvent.IsSet() {
		firstStopRequest = true
		p.fetchStopPhases[safeID] = "cancel_requested"
		stopEvent.Set()
		task.cancel()
	}
	identity := p.fetchRunIdentity[safeID]
	if identity != nil {
		if value, isString := identity["run_id"].(string); isString {
			runID = value
			hasRunID = true
		}
	}
	p.fetchMu.Unlock()
	var taskError error
	var timeoutError error
	stopStarted := time.Now()
	var pipelineCancel func(ctx context.Context) error
	if firstStopRequest && hasRunID {
		pipelineCancel = func(cancelCtx context.Context) error {
			return p.cancelPipelineRun(cancelCtx, safeID, runID)
		}
	}
	waitErr := waitForFetchStop(ctx, task, pipelineCancel, safeID, runID)
	if errors.Is(waitErr, errTimeout) {
		stopPhase := "unknown"
		p.fetchMu.Lock()
		if value, known := p.fetchStopPhases[safeID]; known {
			stopPhase = value
		}
		p.fetchMu.Unlock()
		timeoutError = BuildError(StatusCodeContextProactiveRuntimeTimeout,
			exception.WithMsg(fmt.Sprintf("fetch run stop finalization timed out (stage=%s)", stopPhase)))
		logger.Warn(logger.ComponentAgentCore).
			Str("service_id", safeID).
			Str("run_id", runID).
			Str("stage", stopPhase).
			Float64("elapsed_seconds", time.Since(stopStarted).Seconds()).
			Msg("PersonalContext fetch run stop timed out")
		if hasRunID {
			p.invalidatedFetchRuns[pipelineRunKey{safeID, runID}] = struct{}{}
			if p.pipelineService != nil {
				if invalidateErr := p.pipelineService.InvalidateRun(safeID, runID); invalidateErr != nil {
					_ = invalidateErr
				}
			}
		}
		p.fetchMu.Lock()
		progress := p.fetchRunProgress[safeID]
		if progress == nil {
			progress = map[string]any{}
		}
		progressPercent, _ := progress["progress_percent"].(int)
		redacted := RedactText(timeoutError, 512)
		p.fetchRunProgress[safeID] = FetchRunStatus(safeID, "failed",
			intValue(progress["total_items"]), intValue(progress["completed_items"]),
			intValue(progress["failed_items"]), intValue(progress["quarantined_items"]),
			anyToItemErrors(progress["item_errors"]), intValue(progress["omitted_item_errors"]),
			&redacted, "processing", progressPercent, true)
		if _, hasCount := progress["created_node_count"]; hasCount {
			updatedProgress := p.fetchRunProgress[safeID]
			updatedProgress["created_node_count"] = progress["created_node_count"]
			updatedProgress["updated_node_count"] = progress["updated_node_count"]
			updatedProgress["no_new_content"] = false
		}
		p.fetchStates[safeID] = FetchStateFailed
		p.fetchErrors[safeID] = RedactText(timeoutError, 512)
		p.fetchMu.Unlock()
	} else if waitErr != nil && !errors.Is(waitErr, context.Canceled) {
		taskError = waitErr
		p.fetchMu.Lock()
		p.fetchStates[safeID] = FetchStateFailed
		p.fetchErrors[safeID] = RedactText(waitErr, 512)
		p.fetchMu.Unlock()
	}
	// finally 块
	p.fetchMu.Lock()
	taskSettled := task.isSettled()
	if taskSettled {
		if retainErr := p.retainFetchRun(safeID); retainErr != nil && taskError == nil {
			taskError = retainErr
		}
		if _, present := p.activeFetchRunTasks[safeID]; present && taskSettled {
			delete(p.activeFetchRunTasks, safeID)
			delete(p.activeFetchRunStopEvents, safeID)
			delete(p.fetchStopPhases, safeID)
		}
	}
	progress = p.fetchRunProgress[safeID]
	if progress == nil {
		progress = map[string]any{}
	}
	runState, _ = progress["run_state"].(string)
	if taskSettled && taskError == nil && runState == "stopping" {
		progressPercent, _ := progress["progress_percent"].(int)
		p.fetchRunProgress[safeID] = FetchRunStatus(safeID, "cancelled",
			intValue(progress["total_items"]), intValue(progress["completed_items"]),
			intValue(progress["failed_items"]), intValue(progress["quarantined_items"]),
			anyToItemErrors(progress["item_errors"]), intValue(progress["omitted_item_errors"]),
			nil, "processing", progressPercent, true)
	}
	if p.fetchStates[safeID] == FetchStateStopping {
		scheduler := p.fetchTasks[safeID]
		nextState := FetchStateStopped
		if scheduler != nil && !scheduler.isSettled() {
			nextState = FetchStateRunning
		}
		p.fetchStates[safeID] = nextState
	}
	p.fetchMu.Unlock()
	if taskError != nil {
		return taskError
	}
	if timeoutError != nil {
		return timeoutError
	}
	return nil
}

// intValue 进度取值转 int（兼容 int/float64 两形态）。
func intValue(value any) int {
	if typed, ok := value.(int); ok {
		return typed
	}
	if typed, ok := value.(float64); ok {
		return int(typed)
	}
	return 0
}

// anyToItemErrors 进度取值转条目错误列表（类型不符返回 nil）。
func anyToItemErrors(value any) []map[string]any {
	if typed, ok := value.([]map[string]any); ok {
		return typed
	}
	return nil
}

// StopFetchService 停止单个 provider，截止期到即中止其活跃 run。
// Python: personal_context.py:1439 stop_fetch_service
func (p *PersonalContext) StopFetchService(ctx context.Context, serviceID string, timeout time.Duration) error {
	if timeout <= 0 {
		return BuildError(StatusCodeContextProactiveRuntimeTimeout,
			exception.WithMsg("timeout_seconds must be greater than zero"))
	}
	safeID, err := safeServiceID(serviceID)
	if err != nil {
		return err
	}
	p.fetchMu.Lock()
	config := p.config
	knownService := false
	if config != nil {
		for _, item := range config.FetchServices {
			if item.ServiceID == safeID {
				knownService = true
				break
			}
		}
	}
	if config == nil || !knownService {
		p.fetchMu.Unlock()
		return stateError("unknown fetch service")
	}
	var scheduled, manual *fetchSchedulerTask
	if task, present := p.fetchTasks[safeID]; present {
		if task.isSettled() {
			delete(p.fetchTasks, safeID)
			delete(p.fetchStopEvents, safeID)
			delete(p.fetchProviders, safeID)
		} else {
			scheduled = task
		}
	}
	if task, present := p.manualFetchTasks[safeID]; present {
		if task.isSettled() {
			delete(p.manualFetchTasks, safeID)
		} else {
			manual = task
		}
	}
	var tasks []*fetchSchedulerTask
	if scheduled != nil {
		tasks = append(tasks, scheduled)
	}
	if manual != nil && manual != scheduled {
		tasks = append(tasks, manual)
	}
	event := p.fetchStopEvents[safeID]
	if len(tasks) == 0 {
		delete(p.fetchRunning, safeID)
		p.fetchStates[safeID] = FetchStateStopped
		p.fetchMu.Unlock()
		return nil
	}
	p.fetchStates[safeID] = FetchStateStopping
	if event != nil {
		event.Set()
	}
	for _, task := range tasks {
		task.cancel()
	}
	p.fetchMu.Unlock()
	// Python asyncio.wait(tasks, timeout) 等价：等待全部落定。
	deadline := time.Now().Add(timeout)
	timedOut := false
	var taskError error
	for _, task := range tasks {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			timedOut = true
			break
		}
		waitCtx, waitCancel := context.WithTimeout(ctx, remaining)
		result, _ := task.wait(waitCtx)
		waitCancel()
		if waitCtx.Err() != nil && !task.isSettled() {
			timedOut = true
			break
		}
		if result != nil && !errors.Is(result, context.Canceled) {
			if taskError == nil {
				taskError = result
			}
		}
	}
	p.fetchMu.Lock()
	if scheduled != nil && scheduled.isSettled() {
		if current, present := p.fetchTasks[safeID]; present && current == scheduled {
			delete(p.fetchTasks, safeID)
			delete(p.fetchStopEvents, safeID)
			delete(p.fetchProviders, safeID)
		}
	}
	if manual != nil && manual.isSettled() {
		if current, present := p.manualFetchTasks[safeID]; present && current == manual {
			delete(p.manualFetchTasks, safeID)
		}
	}
	var currentTasks []*fetchSchedulerTask
	for _, task := range []*fetchSchedulerTask{p.fetchTasks[safeID], p.manualFetchTasks[safeID]} {
		if task != nil && !task.isSettled() {
			currentTasks = append(currentTasks, task)
		}
	}
	if len(currentTasks) > 0 {
		p.fetchStates[safeID] = FetchStateFailed
	} else {
		delete(p.fetchRunning, safeID)
		p.fetchStates[safeID] = FetchStateStopped
	}
	p.fetchMu.Unlock()
	if timedOut {
		return BuildError(StatusCodeContextProactiveRuntimeTimeout,
			exception.WithMsg("fetch service stop timed out"))
	}
	if taskError != nil {
		return taskError
	}
	return nil
}

// Snapshot 返回有界无凭据运行时快照。
// Python: personal_context.py:1523 snapshot
func (p *PersonalContext) Snapshot() (*PersonalContextStatus, error) {
	p.stateLockMu.Lock()
	config := p.config
	state := p.state
	var lastError map[string]any
	if p.lastError != nil {
		lastError = deepCopyMap(p.lastError)
	}
	p.stateLockMu.Unlock()
	pipeline := p.pipelineService
	pipelineRunning := false
	if pipeline != nil {
		pipelineRunning = pipeline.IsRunning()
	}
	statusState := state
	if state == PersonalContextStateRunning && !pipelineRunning {
		statusState = PersonalContextStateFailed
		if lastError == nil {
			lastError = map[string]any{
				"code":      StatusCodeContextProactiveStateInvalid.Code(),
				"status":    StatusCodeContextProactiveStateInvalid.Name(),
				"message":   "PersonalContext pipeline stopped unexpectedly",
				"operation": "snapshot",
			}
		}
	}
	contextRoot := p.contextRootPath()
	description := filepath.Join(contextRoot, "description.md")
	contextReady := false
	if raw, readErr := os.ReadFile(description); readErr == nil {
		contextReady = strings.TrimSpace(string(raw)) != ""
	}
	fetchServiceStates := map[string]string{}
	for key, value := range p.fetchStates {
		fetchServiceStates[key] = value
	}
	fetchServiceErrors := map[string]string{}
	for key, value := range p.fetchErrors {
		fetchServiceErrors[key] = value
	}
	fetchRunProgress := map[string]map[string]any{}
	for key, value := range p.fetchRunProgress {
		fetchRunProgress[key] = deepCopyMap(value)
	}
	pipelineQueueSize := 0
	if p.pipelineQueue != nil {
		pipelineQueueSize = p.pipelineQueue.Size()
	}
	return &PersonalContextStatus{
		Configured:         config != nil,
		CollectionEnabled:  config != nil && config.CollectionEnabled,
		AgentUseEnabled:    config != nil && config.AgentUseEnabled,
		State:              statusState,
		PipelineRunning:    pipelineRunning,
		PipelineQueueSize:  pipelineQueueSize,
		FetchServiceStates: fetchServiceStates,
		FetchServiceErrors: fetchServiceErrors,
		FetchRunProgress:   fetchRunProgress,
		ContextRoot:        contextRoot,
		ContextReady:       contextReady,
		LastError:          lastError,
	}, nil
}

// DeactivateRuntime 停止完整 Core 运行时（含待定授权任务）。
// Python: personal_context.py:1568 deactivate_runtime
func (p *PersonalContext) DeactivateRuntime(ctx context.Context, timeout time.Duration) error {
	return p.deactivateRuntime(ctx, timeout, true, false)
}

// deactivateRuntime 在统一截止期下停止全部 provider 任务与唯一 pipeline。
// Python: personal_context.py:1576 _deactivate_runtime
func (p *PersonalContext) deactivateRuntime(ctx context.Context, timeout time.Duration,
	cancelAuthorization bool, cancelFetchRuns bool) error {
	if timeout <= 0 {
		return BuildError(StatusCodeContextProactiveRuntimeTimeout,
			exception.WithMsg("timeout_seconds must be greater than zero"))
	}
	deadline := time.Now().Add(timeout)
	p.stateLockMu.Lock()
	if p.state == PersonalContextStateCreated {
		p.stateLockMu.Unlock()
		return nil
	}
	if cancelAuthorization {
		p.cancelAuthorization(false)
	}
	p.state = PersonalContextStateStopping
	activationDone := p.activationTaskDone
	activationActive := p.activationStarted
	p.stateLockMu.Unlock()
	var stopError error
	if cancelFetchRuns {
		p.fetchMu.Lock()
		var activeRuns []pipelineRunKey
		for serviceID, task := range p.activeFetchRunTasks {
			if task.isSettled() {
				continue
			}
			if identity := p.fetchRunIdentity[serviceID]; identity != nil {
				if runID, isString := identity["run_id"].(string); isString {
					activeRuns = append(activeRuns, pipelineRunKey{serviceID, runID})
				}
			}
		}
		for _, event := range p.fetchStopEvents {
			event.Set()
		}
		for _, task := range p.fetchTasks {
			task.cancel()
		}
		for _, task := range p.manualFetchTasks {
			task.cancel()
		}
		for _, task := range p.activeFetchRunTasks {
			task.cancel()
		}
		p.fetchMu.Unlock()
		if len(activeRuns) > 0 {
			// Fetch 取消会把 rollback 排在活跃 Pipeline 事件之后；先取消该
			// 事件再等待 fetch 清理。
			remaining := time.Until(deadline)
			if remaining > 0 {
				cancelCtx, cancelCancel := context.WithTimeout(ctx, minDuration(corePipelineCancelGrace, remaining))
				for _, run := range activeRuns {
					if cancelErr := p.cancelPipelineRun(cancelCtx, run.serviceID, run.runID); cancelErr != nil {
						stopError = cancelErr
					}
				}
				cancelCancel()
			}
		}
	}
	if activationActive && activationDone != nil {
		remaining := time.Until(deadline)
		if remaining > 0 {
			timer := time.NewTimer(remaining)
			select {
			case <-activationDone:
				timer.Stop()
			case <-timer.C:
				stopError = BuildError(StatusCodeContextProactiveRuntimeTimeout,
					exception.WithMsg("PersonalContext activation stop timed out"))
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
		} else {
			stopError = BuildError(StatusCodeContextProactiveRuntimeTimeout,
				exception.WithMsg("PersonalContext stop timed out"))
		}
	}
	serviceIDs := map[string]struct{}{}
	p.fetchMu.Lock()
	for serviceID := range p.fetchTasks {
		serviceIDs[serviceID] = struct{}{}
	}
	for serviceID := range p.manualFetchTasks {
		serviceIDs[serviceID] = struct{}{}
	}
	for serviceID := range p.activeFetchRunTasks {
		serviceIDs[serviceID] = struct{}{}
	}
	p.fetchMu.Unlock()
	sortedServiceIDs := make([]string, 0, len(serviceIDs))
	for serviceID := range serviceIDs {
		sortedServiceIDs = append(sortedServiceIDs, serviceID)
	}
	sort.Strings(sortedServiceIDs)
	if len(sortedServiceIDs) > 0 {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			stopError = BuildError(StatusCodeContextProactiveRuntimeTimeout,
				exception.WithMsg("PersonalContext stop timed out"))
		} else {
			for _, serviceID := range sortedServiceIDs {
				if stopErr := p.StopFetchService(ctx, serviceID, remaining); stopErr != nil && stopError == nil {
					stopError = stopErr
				}
			}
		}
	}
	pipeline := p.pipelineService
	if pipeline != nil {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			if stopError == nil {
				stopError = BuildError(StatusCodeContextProactiveRuntimeTimeout,
					exception.WithMsg("PersonalContext stop timed out"))
			}
		} else {
			stopCtx, stopCancel := context.WithTimeout(ctx, remaining)
			if pipelineErr := pipeline.Stop(stopCtx, remaining); pipelineErr != nil && stopError == nil {
				stopError = pipelineErr
			}
			stopCancel()
		}
	}
	pipelineRunning := false
	if pipeline != nil {
		pipelineRunning = pipeline.IsRunning()
	}
	activationRunning := activationActive && activationDone != nil
	select {
	case <-activationDone:
		activationRunning = false
	default:
	}
	if !pipelineRunning {
		p.pipelineService = nil
	}
	if !activationRunning && p.activationTaskDone == activationDone {
		p.activationTaskDone = nil
		p.activationStarted = false
	}
	activeTasks := 0
	p.fetchMu.Lock()
	for _, tasks := range []map[string]*fetchSchedulerTask{p.fetchTasks, p.manualFetchTasks, p.activeFetchRunTasks} {
		for _, task := range tasks {
			if !task.isSettled() {
				activeTasks++
			}
		}
	}
	p.fetchMu.Unlock()
	runtimeStillRunning := activeTasks > 0 || pipelineRunning || activationRunning
	p.stateLockMu.Lock()
	if stopError != nil || runtimeStillRunning {
		p.state = PersonalContextStateFailed
	} else {
		p.state = PersonalContextStateStopped
	}
	if stopError != nil {
		p.setLastError(stopError, "deactivate_runtime")
	} else if runtimeStillRunning {
		p.setLastError(stateError("PersonalContext runtime stop did not complete"), "deactivate_runtime")
	}
	pendingStopError := stopError
	p.stateLockMu.Unlock()
	return pendingStopError
}

// minDuration 时长最小值。
func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

// setLastError 登记最近错误。
// Python: personal_context.py:2782 _set_last_error
func (p *PersonalContext) setLastError(err error, operation string) {
	var baseErr *exception.BaseError
	message := ""
	statusName := ""
	code := 0
	if errors.As(err, &baseErr) {
		message = baseErr.Message()
		statusName = baseErr.Status().Name()
		code = baseErr.Code()
	} else {
		message = err.Error()
	}
	p.lastError = map[string]any{
		"code":      code,
		"status":    statusName,
		"message":   RedactText(message, 512),
		"operation": operation,
	}
}

// CreateFetchProvider 工厂构造 provider。
// Python: personal_context.py:1758 _create_fetch_provider
func (p *PersonalContext) createFetchProvider(config *PersonalContextFetchServiceConfig) (ContextFetchService, error) {
	factory, known := p.providerFactories[config.Provider]
	if !known {
		return nil, BuildError(StatusCodeContextProactiveConfigInvalid,
			exception.WithMsg("unsupported fetch provider"))
	}
	return factory(config, p.home)
}

// startFetchRunTask 在调用方持有 fetch 锁时创建并登记一轮。
// Python: personal_context.py:1764 _start_fetch_run_task
func (p *PersonalContext) startFetchRunTask(serviceID string, provider ContextFetchService,
	trigger string) (*fetchSchedulerTask, error) {
	if existing, present := p.activeFetchRunTasks[serviceID]; present {
		if !existing.isSettled() {
			return nil, stateError(fmt.Sprintf("fetch service is already running: %s", serviceID))
		}
	}
	stopEvent := NewStopEvent()
	runID := newRunID()
	p.fetchRunIdentity[serviceID] = map[string]any{
		"run_id":      runID,
		"started_at":  utcNow(),
		"finished_at": nil,
	}
	previousProgress := p.fetchRunProgress[serviceID]
	quarantinedItems, omitted := 0, 0
	var itemErrors []map[string]any
	if previousProgress != nil {
		quarantinedItems = intValue(previousProgress["quarantined_items"])
		itemErrors = anyToItemErrors(previousProgress["item_errors"])
		omitted = intValue(previousProgress["omitted_item_errors"])
	}
	p.fetchRunProgress[serviceID] = FetchRunStatus(serviceID, "running",
		0, 0, 0, quarantinedItems, itemErrors, omitted, nil, "processing", 0, false)
	runCtx, runCancel := context.WithCancel(context.Background())
	task := newFetchSchedulerTask(runCancel)
	go func() {
		task.finish(p.runFetchOnce(runCtx, serviceID, provider, stopEvent, runID, trigger == "manual"))
	}()
	p.activeFetchRunTasks[serviceID] = task
	p.activeFetchRunStopEvents[serviceID] = stopEvent
	return task, nil
}

// newRunID 生成 run 标识（uuid4().hex 等价：32 位随机 hex）。
// Python: personal_context.py:1777 run_id 生成与身份
func newRunID() string {
	digest := sha256.Sum256([]byte(fmt.Sprintf("%d:%d", time.Now().UnixNano(), time.Now().UTC().UnixNano())))
	return hex.EncodeToString(digest[:16])
}

// discardFetchRunTask 在调用方持有 fetch 锁时遗忘已终结轮次。
// Python: personal_context.py:1801 _discard_fetch_run_task
func (p *PersonalContext) discardFetchRunTask(serviceID string, task *fetchSchedulerTask) {
	settled := task.isSettled()
	if settled {
		if retainErr := p.retainFetchRun(serviceID); retainErr != nil {
			_ = retainErr
		}
	}
	if current, present := p.activeFetchRunTasks[serviceID]; present && current == task {
		delete(p.activeFetchRunTasks, serviceID)
		delete(p.activeFetchRunStopEvents, serviceID)
	}
}

// runFetchService 单服务定时调度循环。
// Python: personal_context.py:1810 _run_fetch_service
func (p *PersonalContext) runFetchService(ctx context.Context, serviceID string, stopEvent *stopEvent) error {
	config := p.serviceConfig(serviceID)
	if config == nil {
		return stateError("unknown fetch service")
	}
	interval := time.Duration(config.IntervalSeconds * float64(time.Second))
	defer func() {
		p.fetchMu.Lock()
		if _, present := p.fetchTasks[serviceID]; present {
			delete(p.fetchTasks, serviceID)
			delete(p.fetchStopEvents, serviceID)
			delete(p.fetchProviders, serviceID)
		}
		if _, running := p.fetchRunning[serviceID]; !running {
			p.fetchStates[serviceID] = FetchStateStopped
		}
		p.fetchMu.Unlock()
	}()
	for !stopEvent.IsSet() {
		if err := stopEvent.Wait(ctx, interval); err != nil {
			if err == errTimeout {
				// 定时间隔到期
			} else {
				return nil
			}
		}
		if stopEvent.IsSet() {
			return nil
		}
		p.fetchMu.Lock()
		if _, running := p.fetchRunning[serviceID]; running {
			p.fetchMu.Unlock()
			continue
		}
		provider := p.fetchProviders[serviceID]
		p.fetchRunning[serviceID] = struct{}{}
		if p.fetchStates[serviceID] != FetchStateStopping {
			p.fetchStates[serviceID] = FetchStateRunning
		}
		runTask, runErr := p.startFetchRunTask(serviceID, provider, "scheduled")
		if runErr != nil {
			delete(p.fetchRunning, serviceID)
			p.fetchMu.Unlock()
			return runErr
		}
		p.fetchMu.Unlock()
		runDone, _ := runTask.wait(ctx)
		p.fetchMu.Lock()
		if runDone != nil && !errors.Is(runDone, context.Canceled) {
			if p.fetchStates[serviceID] != FetchStateStopping {
				p.fetchStates[serviceID] = FetchStateFailed
			}
			p.fetchErrors[serviceID] = RedactText(runDone, 512)
		} else {
			if p.fetchStates[serviceID] != FetchStateStopping {
				p.fetchStates[serviceID] = FetchStateRunning
				delete(p.fetchErrors, serviceID)
			}
		}
		p.discardFetchRunTask(serviceID, runTask)
		delete(p.fetchRunning, serviceID)
		p.fetchMu.Unlock()
	}
	return nil
}

// runManualFetchOnce 手动单次轮次包装。
// Python: personal_context.py:1860 _run_manual_fetch_once
func (p *PersonalContext) runManualFetchOnce(ctx context.Context, serviceID string, runTask *fetchSchedulerTask) error {
	runDone, _ := runTask.wait(ctx)
	p.fetchMu.Lock()
	defer p.fetchMu.Unlock()
	if runDone != nil && !errors.Is(runDone, context.Canceled) {
		if p.fetchStates[serviceID] != FetchStateStopping {
			p.fetchStates[serviceID] = FetchStateFailed
		}
		p.fetchErrors[serviceID] = RedactText(runDone, 512)
	} else {
		if p.fetchStates[serviceID] != FetchStateStopping {
			scheduler := p.fetchTasks[serviceID]
			nextState := FetchStateStopped
			if scheduler != nil && !scheduler.isSettled() {
				nextState = FetchStateRunning
			}
			p.fetchStates[serviceID] = nextState
			delete(p.fetchErrors, serviceID)
		}
	}
	delete(p.manualFetchTasks, serviceID)
	p.discardFetchRunTask(serviceID, runTask)
	delete(p.fetchRunning, serviceID)
	return runDone
}

// GetFetchRunStatus 返回指定轮次或有界的服务 run 历史。
// Python: personal_context.py:1892 get_fetch_run_status
func (p *PersonalContext) GetFetchRunStatus(serviceID *string, runID *string) (any, error) {
	if runID != nil && (serviceID == nil || strings.TrimSpace(*runID) == "") {
		return nil, stateError("run_id requires service_id and a non-empty string")
	}
	p.stateLockMu.Lock()
	var ids []string
	if p.config != nil {
		for _, service := range p.config.FetchServices {
			ids = append(ids, service.ServiceID)
		}
	}
	if serviceID != nil {
		safeID, safeErr := safeServiceID(*serviceID)
		if safeErr != nil {
			p.stateLockMu.Unlock()
			return nil, safeErr
		}
		known := false
		for _, id := range ids {
			if id == safeID {
				known = true
				break
			}
		}
		if !known {
			p.stateLockMu.Unlock()
			return nil, stateError("unknown fetch service")
		}
		ids = []string{safeID}
	}
	p.stateLockMu.Unlock()
	p.fetchMu.Lock()
	defer p.fetchMu.Unlock()
	var groups []map[string]any
	for _, item := range ids {
		records := make([]map[string]any, 0, len(p.fetchRunHistory[item]))
		for _, record := range p.fetchRunHistory[item] {
			records = append(records, deepCopyMap(record))
		}
		identity := p.fetchRunIdentity[item]
		if identity != nil {
			current := deepCopyMap(p.fetchRunProgress[item])
			for key, value := range identity {
				current[key] = deepCopyAny(value)
			}
			filtered := []map[string]any{current}
			identityRunID, _ := identity["run_id"].(string)
			for _, entry := range records {
				entryRunID, _ := entry["run_id"].(string)
				if entryRunID != identityRunID {
					filtered = append(filtered, entry)
				}
			}
			records = filtered
		}
		group := map[string]any{"service_id": item, "runs": records}
		groups = append(groups, group)
		if runID != nil {
			for _, record := range records {
				recordRunID, _ := record["run_id"].(string)
				if recordRunID == *runID {
					return record, nil
				}
			}
			return nil, stateError("fetch run not found or expired")
		}
	}
	if serviceID != nil && len(groups) > 0 {
		return groups[0], nil
	}
	return map[string]any{"services": groups}, nil
}

// runHistoryPath 服务 run 历史路径。
// Python: personal_context.py:1924 _run_history_path
func (p *PersonalContext) runHistoryPath(serviceID string) (string, error) {
	safeID, err := safeServiceID(serviceID)
	if err != nil {
		return "", err
	}
	segment, segmentErr := ServiceStorageSegment(safeID)
	if segmentErr != nil {
		return "", segmentErr
	}
	path := filepath.Join(p.home, "state", "run-history", segment+".json")
	if err := assertNoSymlinkChain(path); err != nil {
		return "", err
	}
	return path, nil
}

// readRunHistory 读取服务 run 历史。
// Python: personal_context.py:1929 _read_run_history
func (p *PersonalContext) readRunHistory(serviceID string) ([]map[string]any, error) {
	path, pathErr := p.runHistoryPath(serviceID)
	if pathErr != nil {
		return nil, pathErr
	}
	if !pipelinePathExists(path) {
		return nil, nil
	}
	info, statErr := os.Stat(path)
	if statErr != nil {
		return nil, fileError("fetch run history is invalid", statErr)
	}
	if info.Size() > coreRunHistoryMaxBytes {
		return nil, fileError("fetch run history is invalid", errTimeout)
	}
	raw, readErr := os.ReadFile(path)
	if readErr != nil {
		return nil, fileError("fetch run history is invalid", readErr)
	}
	var data struct {
		SchemaVersion int              `json:"schema_version"`
		Runs          []map[string]any `json:"runs"`
	}
	if jsonErr := json.Unmarshal(raw, &data); jsonErr != nil ||
		data.SchemaVersion < 1 || data.SchemaVersion > 3 || len(data.Runs) > coreRunHistoryMaxRecords {
		return nil, fileError("fetch run history is invalid", jsonErr)
	}
	// Python 逐条字段/时间戳/run_id 校验（schema 1 补缺省；终态必需）。
	seen := map[string]struct{}{}
	records := make([]map[string]any, 0, len(data.Runs))
	for _, record := range data.Runs {
		if data.SchemaVersion == 1 {
			if _, present := record["failed_items"]; !present {
				record["failed_items"] = 0
			}
			if _, present := record["quarantined_items"]; !present {
				record["quarantined_items"] = 0
			}
			if _, present := record["item_errors"]; !present {
				record["item_errors"] = []any{}
			}
			if _, present := record["omitted_item_errors"]; !present {
				record["omitted_item_errors"] = 0
			}
		}
		runState, _ := record["run_state"].(string)
		switch runState {
		case "succeeded", "partial_succeeded", "failed", "cancelled":
		default:
			return nil, fileError("fetch run history is invalid", errTimeout)
		}
		identifier, isString := record["run_id"].(string)
		if !isString || !runHistoryHexPattern.MatchString(identifier) {
			return nil, fileError("fetch run history is invalid", errTimeout)
		}
		if _, duplicated := seen[identifier]; duplicated {
			return nil, fileError("fetch run history is invalid", errTimeout)
		}
		seen[identifier] = struct{}{}
		for _, field := range []string{"started_at", "finished_at"} {
			value, isStr := record[field].(string)
			if !isStr {
				return nil, fileError("fetch run history is invalid", errTimeout)
			}
			if _, parseErr := time.Parse(time.RFC3339Nano, strings.Replace(value, "Z", "+00:00", 1)); parseErr != nil {
				return nil, fileError("fetch run history is invalid", parseErr)
			}
		}
		records = append(records, record)
	}
	return records, nil
}

// writeRunHistory 写服务 run 历史（临时文件 + replace）。
// Python: personal_context.py:1992 _write_run_history
func (p *PersonalContext) writeRunHistory(serviceID string, records []map[string]any) error {
	path, pathErr := p.runHistoryPath(serviceID)
	if pathErr != nil {
		return pathErr
	}
	if mkdirErr := os.MkdirAll(filepath.Dir(path), 0o755); mkdirErr != nil {
		return fileError("fetch run history write failed", mkdirErr)
	}
	encoded, marshalErr := json.Marshal(map[string]any{"schema_version": 3, "runs": records})
	if marshalErr != nil {
		return fileError("fetch run history write failed", marshalErr)
	}
	if len(encoded) > coreRunHistoryMaxBytes {
		return fileError("fetch run history write failed", errTimeout)
	}
	tempFile, createErr := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".")
	if createErr != nil {
		return fileError("fetch run history write failed", createErr)
	}
	temporary := tempFile.Name()
	defer func() { _ = os.Remove(temporary) }()
	if _, writeErr := tempFile.Write(encoded); writeErr != nil {
		_ = tempFile.Close()
		return fileError("fetch run history write failed", writeErr)
	}
	if syncErr := tempFile.Sync(); syncErr != nil {
		_ = tempFile.Close()
		return fileError("fetch run history write failed", syncErr)
	}
	if closeErr := tempFile.Close(); closeErr != nil {
		return fileError("fetch run history write failed", closeErr)
	}
	if replaceErr := os.Rename(temporary, path); replaceErr != nil {
		return fileError("fetch run history write failed", replaceErr)
	}
	return nil
}

// RemoveFetchRunHistory 移除服务终态记录并返回回滚快照。
// Python: personal_context.py:2013 remove_fetch_run_history
func (p *PersonalContext) RemoveFetchRunHistory(serviceID string) ([]map[string]any, error) {
	records, readErr := p.readRunHistory(serviceID)
	if readErr != nil {
		return nil, readErr
	}
	path, pathErr := p.runHistoryPath(serviceID)
	if pathErr != nil {
		return nil, pathErr
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	p.fetchMu.Lock()
	delete(p.fetchRunHistory, serviceID)
	delete(p.fetchRunIdentity, serviceID)
	p.fetchMu.Unlock()
	return records, nil
}

// RestoreFetchRunHistory 回滚恢复服务 run 历史。
// Python: personal_context.py:2021 restore_fetch_run_history
func (p *PersonalContext) RestoreFetchRunHistory(serviceID string, records []map[string]any) error {
	if err := p.writeRunHistory(serviceID, records); err != nil {
		return err
	}
	p.fetchMu.Lock()
	defer p.fetchMu.Unlock()
	restored := make([]map[string]any, 0, len(records))
	for _, record := range records {
		restored = append(restored, deepCopyMap(record))
	}
	p.fetchRunHistory[serviceID] = restored
	return nil
}

// runFetchOnce 一轮 fetch 全生命周期（进度登记 + 终态保留）。
// Python: personal_context.py:2025 _run_fetch_once
func (p *PersonalContext) runFetchOnce(ctx context.Context, serviceID string, provider ContextFetchService,
	stopEvent *stopEvent, runID string, retryQuarantined bool) error {
	if runID == "" {
		runID = newRunID()
	}
	p.fetchMu.Lock()
	identity := p.fetchRunIdentity[serviceID]
	if identity == nil || identity["run_id"] != runID {
		p.fetchRunIdentity[serviceID] = map[string]any{
			"run_id":      runID,
			"started_at":  utcNow(),
			"finished_at": nil,
		}
	}
	previousProgress := p.fetchRunProgress[serviceID]
	quarantinedItems, omitted := 0, 0
	var itemErrors []map[string]any
	if previousProgress != nil {
		quarantinedItems = intValue(previousProgress["quarantined_items"])
		itemErrors = anyToItemErrors(previousProgress["item_errors"])
		omitted = intValue(previousProgress["omitted_item_errors"])
	}
	p.fetchRunResults[serviceID] = map[string]any{
		"created_node_count": 0,
		"updated_node_count": 0,
		"no_new_content":     true,
	}
	p.fetchRunProgress[serviceID] = FetchRunStatus(serviceID, "running",
		0, 0, 0, quarantinedItems, itemErrors, omitted, nil, "processing", 0, false)
	p.fetchMu.Unlock()

	execErr := p.executeFetchOnce(ctx, serviceID, provider, stopEvent, runID, retryQuarantined)
	p.fetchMu.Lock()
	currentProgress := p.fetchRunProgress[serviceID]
	if currentProgress == nil {
		currentProgress = map[string]any{}
	}
	runState, _ := currentProgress["run_state"].(string)
	if execErr != nil && (runState == "running" || runState == "stopping") {
		totalItems := intValue(currentProgress["total_items"])
		completedItems := intValue(currentProgress["completed_items"])
		if errors.Is(execErr, context.Canceled) {
			p.fetchRunProgress[serviceID] = TerminalFetchRunStatus(serviceID, currentProgress,
				"cancelled", totalItems, completedItems, nil, nil, nil, false, nil, nil)
		} else {
			lastError := "fetch run failed before processing"
			p.fetchRunProgress[serviceID] = TerminalFetchRunStatus(serviceID, currentProgress,
				"failed", totalItems, completedItems, nil, nil, nil, false, nil, &lastError)
		}
	}
	if stopEvent != nil && stopEvent.IsSet() {
		p.fetchStopPhases[serviceID] = "history_write"
	}
	retainErr := p.retainFetchRun(serviceID)
	delete(p.fetchStopPhases, serviceID)
	delete(p.invalidatedFetchRuns, pipelineRunKey{serviceID, runID})
	p.fetchMu.Unlock()
	if execErr != nil {
		return execErr
	}
	return retainErr
}

// retainFetchRun 保留一次 run 到历史。
// Python: personal_context.py:2092 _retain_fetch_run
func (p *PersonalContext) retainFetchRun(serviceID string) error {
	identity := p.fetchRunIdentity[serviceID]
	if identity == nil {
		return nil
	}
	progress := p.fetchRunProgress[serviceID]
	if progress == nil {
		progress = map[string]any{}
	}
	runState, _ := progress["run_state"].(string)
	if runState == "running" || runState == "stopping" {
		progress = TerminalFetchRunStatus(serviceID, progress, "cancelled",
			intValue(progress["total_items"]), intValue(progress["completed_items"]),
			nil, nil, nil, false, nil, nil)
		p.fetchRunProgress[serviceID] = progress
	}
	identity["finished_at"] = utcNow()
	result := p.fetchRunResults[serviceID]
	if result != nil {
		for key, value := range result {
			progress[key] = value
		}
		noNewContent, _ := result["no_new_content"].(bool)
		progress["no_new_content"] = noNewContent && runState == "succeeded"
	}
	record := deepCopyMap(progress)
	for key, value := range identity {
		record[key] = deepCopyAny(value)
	}
	runID, _ := identity["run_id"].(string)
	if actualProfile, present := p.fetchRunProfile[serviceID]; present {
		record["actual_profile"] = actualProfile
		delete(p.fetchRunProfile, serviceID)
	}
	retained := []map[string]any{record}
	for _, entry := range p.fetchRunHistory[serviceID] {
		entryRunID, _ := entry["run_id"].(string)
		if entryRunID != runID {
			retained = append(retained, entry)
		}
	}
	if len(retained) > coreRunHistoryMaxRecords {
		retained = retained[:coreRunHistoryMaxRecords]
	}
	p.fetchRunHistory[serviceID] = retained
	delete(p.fetchRunResults, serviceID)
	if writeErr := p.writeRunHistory(serviceID, retained); writeErr != nil {
		delete(p.fetchRunIdentity, serviceID)
		return writeErr
	}
	if _, invalidated := p.invalidatedFetchRuns[pipelineRunKey{serviceID, runID}]; invalidated {
		latest := p.fetchRunProgress[serviceID]
		if latest != nil {
			latestState, _ := latest["run_state"].(string)
			recordState, _ := record["run_state"].(string)
			if latestState == "failed" && recordState != "failed" {
				corrected := deepCopyMap(record)
				for key, value := range latest {
					corrected[key] = deepCopyAny(value)
				}
				retained[0] = corrected
				p.fetchRunHistory[serviceID] = retained
				if writeErr := p.writeRunHistory(serviceID, retained); writeErr != nil {
					delete(p.fetchRunIdentity, serviceID)
					return writeErr
				}
			}
		}
	}
	delete(p.fetchRunIdentity, serviceID)
	return nil
}

// executeFetchOnce 一轮 fetch 执行全链（prepare/fetch/commit/wait_for_commit_point/abort）。
// Python: personal_context.py:2140 _execute_fetch_once
func (p *PersonalContext) executeFetchOnce(ctx context.Context, serviceID string, provider ContextFetchService,
	stopEvent *stopEvent, runID string, retryQuarantined bool) error {
	config := p.serviceConfig(serviceID)
	if config == nil {
		return stateError("unknown fetch service")
	}
	oldCursor := p.readCursor(serviceID)
	runStartedAt := time.Now().UTC()
	var lastCursor map[string]any
	if oldCursor != nil {
		lastCursor = deepCopyMap(oldCursor)
	}
	sawBatch := false
	pipelineWorkEnqueued := false
	attemptedItems := 0
	completedItems := 0
	failedItems := 0
	totalItems := 0
	var preparedCandidates []map[string]any
	var completedBatches []*FetchBatch
	var completedCandidates []map[string]any
	var failedCandidates []map[string]any
	failedAt := utcNow()
	commitCompleted := false
	quarantinedItems, itemErrors := QuarantinedCandidateDiagnostics(oldCursor)
	p.fetchMu.Lock()
	p.fetchRunProgress[serviceID] = FetchRunStatus(serviceID, "running",
		0, 0, 0, quarantinedItems, itemErrors, quarantinedItems-len(itemErrors),
		nil, "processing", 0, false)
	p.fetchMu.Unlock()

	ensureRunActive := func() error {
		if _, invalidated := p.invalidatedFetchRuns[pipelineRunKey{serviceID, runID}]; invalidated {
			return context.Canceled
		}
		return nil
	}
	abortRun := func(discardNewSourceMetadata bool) {
		if stopEvent != nil && stopEvent.IsSet() {
			p.fetchMu.Lock()
			p.fetchStopPhases[serviceID] = "abort"
			p.fetchMu.Unlock()
		}
		if pipelineWorkEnqueued {
			var abortErr error
			if discardNewSourceMetadata {
				abortErr = p.rollbackPipelineRun(serviceID, runID)
			} else {
				abortErr = p.abortPipelineRun(serviceID, runID)
			}
			_ = abortErr
		}
		_ = provider.AbortRun(ctx, runID)
	}
	buildCommittedCursor := func(cursor map[string]any, successfulOrSkipped []map[string]any,
		failures []map[string]any) (map[string]any, error) {
		committedCursor := cursor
		var buildErr error
		committedCursor, buildErr = RecordCompletedCandidates(committedCursor, successfulOrSkipped)
		if buildErr != nil {
			return nil, fileError("cursor payload cannot be compacted safely", buildErr)
		}
		if len(failures) > 0 {
			committedCursor, buildErr = RecordFailedCandidates(committedCursor, failures, failedAt)
			if buildErr != nil {
				return nil, fileError("cursor payload cannot be compacted safely", buildErr)
			}
		}
		normalizedCursor, _, serializeErr := p.serializeCursor(serviceID, committedCursor)
		if serializeErr != nil {
			return nil, serializeErr
		}
		if normalizedCursor == nil {
			return nil, fileError("cursor payload must be an object", nil)
		}
		return normalizedCursor, nil
	}
	commitProviderAndCursor := func(commitCtx context.Context, committedCursor map[string]any) (map[string]any, error) {
		if err := ensureRunActive(); err != nil {
			return nil, err
		}
		if err := provider.CommitRun(commitCtx, runID); err != nil {
			return nil, err
		}
		if err := ensureRunActive(); err != nil {
			return nil, err
		}
		if err := p.writeCursor(serviceID, committedCursor); err != nil {
			return nil, err
		}
		return committedCursor, nil
	}
	waitForCommitPoint := func(committedCursor map[string]any) (bool, map[string]any, error) {
		// 尽管调用方取消仍提交 provider 与游标（shield 语义）。
		commitDone := make(chan error, 1)
		var committedResult map[string]any
		commitCtx, commitCancel := context.WithCancel(context.Background())
		go func() {
			result, err := commitProviderAndCursor(commitCtx, committedCursor)
			committedResult = result
			commitDone <- err
		}()
		cancellationSeen := false
		var commitErr error
	settled:
		for {
			select {
			case commitErr = <-commitDone:
				break settled
			case <-ctx.Done():
				cancellationSeen = true
			}
		}
		if commitErr != nil && errors.Is(commitErr, context.Canceled) && cancellationSeen {
			commitCancel()
			return cancellationSeen, nil, context.Canceled
		}
		commitCancel()
		return cancellationSeen, committedResult, commitErr
	}
	reportProgress := func(phase string) {
		p.fetchMu.Lock()
		p.fetchRunProgress[serviceID] = FetchRunStatus(serviceID, "running",
			totalItems, completedItems, failedItems, quarantinedItems,
			itemErrors, quarantinedItems-len(itemErrors), nil, phase, 0, false)
		p.fetchMu.Unlock()
	}
	var committedCursor map[string]any
	err := func() error {
		prepared, prepareErr := provider.PrepareRun(ctx, runID, runStartedAt, oldCursor, retryQuarantined)
		if prepareErr != nil {
			return prepareErr
		}
		if err := ensureRunActive(); err != nil {
			return err
		}
		candidates, candidatesErr := copyRunCandidates(prepared)
		if candidatesErr != nil {
			return candidatesErr
		}
		preparedCandidates = candidates
		totalItems = len(candidates)
		if config.MaxItemsPerRun != nil && totalItems > *config.MaxItemsPerRun {
			return fetchError("prepare_run exceeded max_items_per_run")
		}
		reportProgress("")
		fetchErr := provider.Fetch(ctx, runID, oldCursor, candidates, func(batch *FetchBatch) error {
			if err := ensureRunActive(); err != nil {
				return err
			}
			if batch == nil {
				return fetchError("provider yielded an invalid batch")
			}
			sawBatch = true
			batchStart := attemptedItems
			batchEnd := batchStart + batch.AttemptedCount
			if config.MaxItemsPerRun != nil && batchEnd > *config.MaxItemsPerRun {
				return fetchError("fetch service exceeded max_items_per_run")
			}
			if batchEnd > totalItems {
				return fetchError("provider yielded more items than its prepared candidates")
			}
			batchCandidates := preparedCandidates[batchStart:batchEnd]
			if len(batchCandidates) != batch.AttemptedCount {
				return fetchError("provider batch does not match its prepared candidates")
			}
			var batchCompletedCandidates []map[string]any
			for _, offset := range append(append([]int{}, batch.SuccessOffsets...), batch.SkippedOffsets...) {
				batchCompletedCandidates = append(batchCompletedCandidates, batchCandidates[offset])
			}
			var batchFailedCandidates []map[string]any
			for _, failure := range batch.Failures {
				offset := intValue(failure["offset"])
				merged := deepCopyMap(batchCandidates[offset])
				merged["item_ref"] = failure["item_ref"]
				merged["code"] = failure["code"]
				merged["message"] = failure["message"]
				batchFailedCandidates = append(batchFailedCandidates, merged)
			}
			// provider 产出空批次以推进无变化游标：仍参与 commit_run，
			// 但不得在无工作时唤醒 Processing/Filesystem Agent pipeline。
			if len(batch.Items) > 0 {
				if err := p.submitBatch(serviceID, runID, batch, &pipelineWorkEnqueued); err != nil {
					return err
				}
				if err := ensureRunActive(); err != nil {
					return err
				}
			}
			attemptedItems = batchEnd
			completedCandidates = append(completedCandidates, batchCompletedCandidates...)
			failedCandidates = append(failedCandidates, batchFailedCandidates...)
			completedItems += len(batch.SuccessOffsets) + len(batch.SkippedOffsets)
			failedItems += len(batch.Failures)
			if batch.NextCursor != nil {
				lastCursor = deepCopyMap(batch.NextCursor)
			} else {
				lastCursor = nil
			}
			completedBatches = append(completedBatches, batch)
			reportProgress("")
			return nil
		})
		if fetchErr != nil {
			return fetchErr
		}
		if !sawBatch && totalItems > 0 {
			return fetchError("provider produced no batch")
		}
		if attemptedItems != totalItems {
			return fetchError("provider did not yield every prepared candidate")
		}
		built, buildErr := buildCommittedCursor(lastCursor, completedCandidates, failedCandidates)
		if buildErr != nil {
			return buildErr
		}
		committedCursor = built
		if pipelineWorkEnqueued {
			reportProgress("organizing")
			if err := p.finishPipelineRun(serviceID, runID); err != nil {
				return err
			}
			if err := ensureRunActive(); err != nil {
				return err
			}
		}
		reportProgress("committing")
		cancelledAtCommit, committed, commitErr := waitForCommitPoint(committedCursor)
		commitCompleted = true
		if commitErr != nil {
			return commitErr
		}
		committedCursor = committed
		quarantinedItems, itemErrors = QuarantinedCandidateDiagnostics(committedCursor)
		if cancelledAtCommit {
			p.fetchMu.Lock()
			current := p.fetchRunProgress[serviceID]
			if current == nil {
				current = map[string]any{}
			}
			p.fetchRunProgress[serviceID] = TerminalFetchRunStatus(serviceID, current,
				"cancelled", totalItems, completedItems, &failedItems, &quarantinedItems,
				itemErrors, true, &[]int{quarantinedItems - len(itemErrors)}[0], nil)
			p.fetchMu.Unlock()
			if stopEvent != nil && stopEvent.IsSet() {
				return errStopRequested
			}
			return context.Canceled
		}
		terminalState := "succeeded"
		if failedItems > 0 {
			if completedItems > 0 {
				terminalState = "partial_succeeded"
			} else {
				terminalState = "failed"
			}
		}
		p.fetchMu.Lock()
		p.fetchRunProgress[serviceID] = FetchRunStatus(serviceID, terminalState,
			totalItems, completedItems, failedItems, quarantinedItems,
			itemErrors, quarantinedItems-len(itemErrors), nil, "processing", 0, false)
		p.fetchMu.Unlock()
		return nil
	}()
	if err == nil || errors.Is(err, errStopRequested) {
		return nil
	}
	if !errors.Is(err, context.Canceled) {
		// 失败分支（BaseError/Exception）
		logger.Warn(logger.ComponentAgentCore).
			Str("service_id", serviceID).
			Str("run_id", runID).
			Int("total_items", totalItems).
			Int("completed_items", completedItems).
			Str("error", DescribeError(err)).
			Msg("PersonalContext fetch run failed")
		abortRun(false)
		p.fetchMu.Lock()
		current := p.fetchRunProgress[serviceID]
		if current == nil {
			current = map[string]any{}
		}
		described := DescribeError(err)
		p.fetchRunProgress[serviceID] = TerminalFetchRunStatus(serviceID, current,
			"failed", totalItems, completedItems, nil, nil, nil, false, nil, &described)
		p.fetchMu.Unlock()
		var baseErr *exception.BaseError
		if errors.As(err, &baseErr) {
			return err
		}
		return fetchError("fetch run failed")
	}
	// 取消分支（Python :2374-2480）
	if _, invalidated := p.invalidatedFetchRuns[pipelineRunKey{serviceID, runID}]; invalidated {
		abortRun(true)
		return nil
	}
	if commitCompleted {
		p.fetchMu.Lock()
		current := p.fetchRunProgress[serviceID]
		if current == nil {
			current = map[string]any{}
		}
		p.fetchRunProgress[serviceID] = TerminalFetchRunStatus(serviceID, current,
			"cancelled", totalItems, completedItems, nil, nil, nil, false, nil, nil)
		p.fetchMu.Unlock()
		return context.Canceled
	}
	if stopEvent == nil || !stopEvent.IsSet() {
		abortRun(false)
		p.fetchMu.Lock()
		current := p.fetchRunProgress[serviceID]
		if current == nil {
			current = map[string]any{}
		}
		p.fetchRunProgress[serviceID] = TerminalFetchRunStatus(serviceID, current,
			"cancelled", totalItems, completedItems, nil, nil, nil, false, nil, nil)
		p.fetchMu.Unlock()
		return context.Canceled
	}
	finalizeErr := func() error {
		if len(completedBatches) == 0 {
			abortRun(true)
		} else {
			built, buildErr := buildCommittedCursor(lastCursor, completedCandidates, failedCandidates)
			if buildErr != nil {
				return buildErr
			}
			committedCursor = built
			if pipelineWorkEnqueued {
				p.fetchMu.Lock()
				p.fetchStopPhases[serviceID] = "retain_pipeline"
				p.fetchMu.Unlock()
				if retainErr := p.retainPipelineRun(serviceID, runID); retainErr != nil {
					return retainErr
				}
			}
			if err := ensureRunActive(); err != nil {
				return err
			}
			p.fetchMu.Lock()
			p.fetchStopPhases[serviceID] = "commit_cursor"
			p.fetchMu.Unlock()
			_, committed, commitErr := waitForCommitPoint(committedCursor)
			if commitErr != nil {
				return commitErr
			}
			committedCursor = committed
			quarantinedItems, itemErrors = QuarantinedCandidateDiagnostics(committedCursor)
		}
		if _, invalidated := p.invalidatedFetchRuns[pipelineRunKey{serviceID, runID}]; invalidated {
			return nil
		}
		p.fetchMu.Lock()
		current := p.fetchRunProgress[serviceID]
		if current == nil {
			current = map[string]any{}
		}
		p.fetchRunProgress[serviceID] = TerminalFetchRunStatus(serviceID, current,
			"cancelled", totalItems, completedItems, &failedItems, &quarantinedItems,
			itemErrors, true, &[]int{quarantinedItems - len(itemErrors)}[0], nil)
		p.fetchMu.Unlock()
		return nil
	}()
	if finalizeErr == nil {
		return nil
	}
	if !errors.Is(finalizeErr, context.Canceled) {
		logger.Warn(logger.ComponentAgentCore).
			Str("service_id", serviceID).
			Str("run_id", runID).
			Int("total_items", totalItems).
			Int("completed_items", completedItems).
			Str("error", DescribeError(finalizeErr)).
			Msg("PersonalContext fetch run cancellation finalization failed")
		abortRun(true)
		p.fetchMu.Lock()
		current := p.fetchRunProgress[serviceID]
		if current == nil {
			current = map[string]any{}
		}
		described := DescribeError(finalizeErr)
		p.fetchRunProgress[serviceID] = TerminalFetchRunStatus(serviceID, current,
			"failed", totalItems, completedItems, nil, nil, nil, false, nil, &described)
		p.fetchMu.Unlock()
		var baseErr *exception.BaseError
		if errors.As(finalizeErr, &baseErr) {
			return finalizeErr
		}
		return fetchError("fetch run cancellation finalization failed")
	}
	abortRun(true)
	if _, invalidated := p.invalidatedFetchRuns[pipelineRunKey{serviceID, runID}]; invalidated {
		return nil
	}
	p.fetchMu.Lock()
	current := p.fetchRunProgress[serviceID]
	if current == nil {
		current = map[string]any{}
	}
	p.fetchRunProgress[serviceID] = TerminalFetchRunStatus(serviceID, current,
		"cancelled", totalItems, completedItems, nil, nil, nil, false, nil, nil)
	p.fetchMu.Unlock()
	return context.Canceled
}

// serviceConfigsEqual 服务配置等值（Python model_copy 比较等价）。
func serviceConfigsEqual(left *PersonalContextFetchServiceConfig, right *PersonalContextFetchServiceConfig) bool {
	leftJSON, leftErr := json.Marshal(left)
	rightJSON, rightErr := json.Marshal(right)
	if leftErr != nil || rightErr != nil {
		return false
	}
	return string(leftJSON) == string(rightJSON)
}

// sourcesEqual source 字段等值。
func sourcesEqual(left map[string]any, right map[string]any) bool {
	return string(mustSortJSON(left)) == string(mustSortJSON(right))
}

// mustSortJSON 排序键紧凑 JSON（失败回退空串标记）。
func mustSortJSON(value any) []byte {
	encoded, err := marshalCompactSorted(value)
	if err != nil {
		return []byte("\x00")
	}
	return encoded
}

// newQueryExecutor 创建查询执行器（max_workers=2）。
func newQueryExecutor() *queryExecutor {
	return &queryExecutor{slots: make(chan struct{}, 2), done: make(chan struct{})}
}

// RunQuery 在执行器内运行一个阻塞查询，返回结果 chan（Python: personal_context.py:808
// _run_query —— loop.run_in_executor(self._query_executor, function, *args)）。
// 关停后新查询立即报错（Python shutdown 后 submit 抛 RuntimeError）。
func (p *PersonalContext) RunQuery(fn func() error) chan error {
	result := make(chan error, 1)
	select {
	case <-p.queryExecutor.done:
		result <- fmt.Errorf("query executor is shut down")
		return result
	default:
	}
	p.queryExecutor.wg.Add(1)
	go func() {
		defer p.queryExecutor.wg.Done()
		defer func() { <-p.queryExecutor.slots }()
		select {
		case p.queryExecutor.slots <- struct{}{}:
		case <-p.queryExecutor.done:
			result <- fmt.Errorf("query executor is shut down")
			return
		}
		result <- fn()
	}()
	return result
}

// Shutdown 关停查询执行器并等待在途查询完成。
// Python: personal_context.py:814 shutdown（executor.shutdown() 默认 wait=True）。
func (p *PersonalContext) Shutdown() {
	p.queryExecutorOnce.Do(func() {
		close(p.queryExecutor.done)
	})
	p.queryExecutor.wg.Wait()
}
