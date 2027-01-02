// PersonalContext Core 授权链（feishu 设备码 + config init 双步）。
// 对应 Python 代码：openjiuwen/harness/personal_context/personal_context.py
// :76-81 常量 / :322-404 授权投影 / :515-523 scopes / :571-626 状态读取 /
// :627-763 authorize_provider / :764-785 _finish_authorization /
// :786-806 _finish_config_init / :1744-1756 _cancel_authorization。
// asyncio.Task → goroutine + done chan（偏差 D-24.3-1 同款）。
package personal_context

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
)

// ──────────────────────────── 常量 ────────────────────────────

// authorizationFailedPrefix 授权失败前缀。Python: :76 _AUTHORIZATION_FAILED
const authorizationFailedPrefix = "Feishu authorization failed"

// authorizationStatusUnavailablePrefix 状态不可用前缀。Python: :77
const authorizationStatusUnavailablePrefix = "Feishu authorization status is unavailable"

// authorizationStepConfigInit config init 步名。Python: :78
const authorizationStepConfigInit = "config_init"

// authorizationStepDeviceAuthorization 设备码步名。Python: :79
const authorizationStepDeviceAuthorization = "device_authorization"

// authorizationConfigInitTimeout config init 超时（30 分钟）。Python: :81
const authorizationConfigInitTimeout = 30.0 * 60.0

// ──────────────────────────── 全局变量 ────────────────────────────

// authorizationSteps 合法步集合。Python: :80 _AUTHORIZATION_STEPS
var authorizationSteps = map[string]bool{
	authorizationStepConfigInit:          true,
	authorizationStepDeviceAuthorization: true,
}

// ──────────────────────────── 结构体 ────────────────────────────

// authorizationTask 后台授权任务的 goroutine 句柄（asyncio.Task 等价物）。
type authorizationTask struct {
	done   chan struct{}
	err    error
	cancel context.CancelFunc
}

// Done 任务是否完成。
func (t *authorizationTask) Done() bool {
	if t == nil {
		return true
	}
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

// Err 任务异常（完成后可读）。
func (t *authorizationTask) Err() error {
	if t == nil {
		return nil
	}
	<-t.done
	return t.err
}

// ──────────────────────────── 导出函数 ────────────────────────────

// SupportedReadScopes 全量 PCS 只读 scope 集。Python: feishu.py:509-513 supported_read_scopes
func SupportedReadScopes() []string {
	return feishuSupportedReadScopes()
}

// GetAuthorizationStatus 读取共享授权状态（不启动授权）。
// Python: :571-587 get_authorization_status
func (p *PersonalContext) GetAuthorizationStatus(provider string) (map[string]any, error) {
	requiredScopes, result, err := p.authorizationStatusSnapshot(provider, nil, nil, "")
	if err != nil {
		return nil, err
	}
	state, _ := result["state"].(string)
	if state == "authorizing" || state == "authorization_failed" {
		return result, nil
	}
	probeError := ""
	var granted map[string]bool
	var configured *bool
	_, grantedScopes, configuredFlag, probeErr := feishuAuthStatus(context.Background(), requiredScopes)
	if probeErr != nil {
		probeError = authorizationFailureText(authorizationStatusUnavailablePrefix, probeErr)
		granted = map[string]bool{}
	} else {
		granted = grantedScopes
		configured = &configuredFlag
	}
	_, result, err = p.authorizationStatusSnapshot(provider, granted, configured, probeError)
	if err != nil {
		return nil, err
	}
	return result, nil
}

// AuthorizeProvider 启动或复用 provider 的用户 OAuth（不暴露令牌）。
// Python: :627-763 authorize_provider（步骤一比一）
func (p *PersonalContext) AuthorizeProvider(ctx context.Context, provider string, reauthorize bool) (map[string]any, error) {
	p.stateLockMu.Lock()
	requiredScopes, err := p.requiredAuthorizationScopes(provider)
	if err != nil {
		p.stateLockMu.Unlock()
		return nil, err
	}
	now := time.Now()
	p.authorizationLock.Lock()
	defer p.authorizationLock.Unlock()
	task := p.authorizationTask
	challenge := p.authorizationChallenge
	if task != nil && !task.Done() {
		return authorizationResult(requiredScopes, nil, task, challenge, p.authorizationError, nil, nil), nil
	}
	if task != nil {
		_ = task.Err() // Python: task.exception() 消费异常
		p.authorizationTask = nil
		p.authorizationChallenge = nil
		task = nil
		challenge = nil
	}
	_, grantedScopes, configured, probeErr := feishuAuthStatus(ctx, requiredScopes)
	if probeErr != nil {
		p.authorizationError = authorizationFailureText(authorizationStatusUnavailablePrefix, probeErr)
		p.authorizationErrorStep = ""
		return authorizationResult(requiredScopes, nil, nil, nil, p.authorizationError, nil, nil), nil
	}
	if !configured {
		// 首次使用：lark-cli 无应用配置。spawn config init --new 并把校验 URL 经
		// 与设备流相同的 challenge 通道交给前端；用户完成后状态回落 not_authorized，
		// 下一次点击走常规设备流登录。
		initCommand, initStdout, initURL, beginErr := feishuBeginConfigInit(ctx)
		if beginErr != nil {
			p.authorizationError = authorizationFailureText(authorizationFailedPrefix, beginErr)
			p.authorizationErrorStep = authorizationStepConfigInit
			return authorizationResult(requiredScopes, nil, nil, nil, p.authorizationError, nil, &p.authorizationErrorStep), nil
		}
		initExpiresAt := githubFormatCandidateTime(now.Add(authorizationConfigInitTimeout * time.Second))
		initCtx, initCancel := context.WithCancel(context.Background())
		initTask := &authorizationTask{done: make(chan struct{}), cancel: initCancel}
		go func() {
			defer close(initTask.done)
			defer initCancel()
			initTask.err = p.finishConfigInit(initCtx, initCommand, initStdout, authorizationConfigInitTimeout)
		}()
		p.authorizationTask = initTask
		p.authorizationChallenge = map[string]any{
			"authorization_step": authorizationStepConfigInit,
			"verification_url":   initURL,
			"expires_at":         initExpiresAt,
			"expires_monotonic":  now.Add(authorizationConfigInitTimeout * time.Second),
		}
		p.authorizationError = ""
		p.authorizationErrorStep = ""
		return authorizationResult(requiredScopes, nil, initTask, p.authorizationChallenge, "", nil, nil), nil
	}
	allGranted := true
	for _, scope := range requiredScopes {
		if !grantedScopes[scope] {
			allGranted = false
			break
		}
	}
	if !reauthorize && allGranted {
		p.authorizationError = ""
		p.authorizationErrorStep = ""
		return authorizationResult(requiredScopes, grantedScopes, nil, nil, "", &configured, nil), nil
	}
	deviceCode, verificationURL, expiresAt, beginErr := feishuBeginAuthorization(ctx, requiredScopes)
	if beginErr != nil {
		p.authorizationError = authorizationFailureText(authorizationFailedPrefix, beginErr)
		p.authorizationErrorStep = authorizationStepDeviceAuthorization
		return authorizationResult(requiredScopes, grantedScopes, nil, nil, p.authorizationError, &configured, &p.authorizationErrorStep), nil
	}
	expiresMonotonic := authorizationExpiryMonotonic(expiresAt, now)
	timeoutBudget := expiresMonotonic.Sub(now)
	if timeoutBudget > 30*time.Minute {
		timeoutBudget = 30 * time.Minute
	}
	if timeoutBudget < time.Second {
		timeoutBudget = time.Second
	}
	authCtx, authCancel := context.WithCancel(context.Background())
	authTask := &authorizationTask{done: make(chan struct{}), cancel: authCancel}
	go func() {
		defer close(authTask.done)
		defer authCancel()
		authErr := feishuFinishAuthorization(authCtx, deviceCode, timeoutBudget.Seconds())
		if authErr != nil {
			authTask.err = authErr
		}
		// Python _finish_authorization finally 段：任务归属校验后清理挑战/错误
		p.authorizationLock.Lock()
		defer p.authorizationLock.Unlock()
		if p.authorizationTask == authTask {
			p.authorizationTask = nil
			p.authorizationChallenge = nil
			if authErr != nil {
				p.authorizationError = authorizationFailureText(authorizationFailedPrefix, authErr)
				p.authorizationErrorStep = authorizationStepDeviceAuthorization
			} else {
				p.authorizationError = ""
				p.authorizationErrorStep = ""
			}
		}
	}()
	p.authorizationTask = authTask
	p.authorizationChallenge = map[string]any{
		"authorization_step": authorizationStepDeviceAuthorization,
		"verification_url":   verificationURL,
		"expires_at":         expiresAt,
		"expires_monotonic":  expiresMonotonic,
	}
	p.authorizationError = ""
	p.authorizationErrorStep = ""
	return authorizationResult(requiredScopes, grantedScopes, authTask, p.authorizationChallenge, "", nil, nil), nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// requiredAuthorizationScopes 仅 feishu 支持 provider 授权。
// Python: :515-522 _required_authorization_scopes
func (p *PersonalContext) requiredAuthorizationScopes(provider string) ([]string, error) {
	if provider != "feishu" {
		return nil, stateError("provider authorization is only supported for feishu")
	}
	if p.config == nil {
		return nil, stateError("PersonalContext has not been configured")
	}
	return feishuSupportedReadScopes(), nil
}

// authorizationStatusSnapshot 状态元数据快照（无外部 CLI 等待）。
// Python: :589-626 _authorization_status_snapshot
func (p *PersonalContext) authorizationStatusSnapshot(provider string, grantedScopes map[string]bool,
	configured *bool, probeError string) ([]string, map[string]any, error) {
	p.stateLockMu.Lock()
	defer p.stateLockMu.Unlock()
	requiredScopes, err := p.requiredAuthorizationScopes(provider)
	if err != nil {
		return nil, nil, err
	}
	p.authorizationLock.Lock()
	defer p.authorizationLock.Unlock()
	task := p.authorizationTask
	challenge := p.authorizationChallenge
	authorizationError := p.authorizationError
	authorizationErrorStep := p.authorizationErrorStep
	if task != nil && task.Done() {
		if authorizationError == "" {
			if taskErr := task.Err(); taskErr != nil {
				authorizationError = authorizationFailureText(authorizationFailedPrefix, taskErr)
				if challenge != nil {
					if rawStep, ok := challenge["authorization_step"].(string); ok && authorizationSteps[rawStep] {
						authorizationErrorStep = rawStep
					}
				}
			}
		}
	}
	if grantedScopes == nil {
		grantedScopes = map[string]bool{}
	}
	result := authorizationResult(requiredScopes, grantedScopes, task, challenge,
		orString(authorizationError, probeError), configured, &authorizationErrorStep)
	return requiredScopes, result, nil
}

// cancelAuthorization 取消授权任务（真实实现，替换 24.3b 前的 no-op 桩）。
// Python: :1744-1756 _cancel_authorization
func (p *PersonalContext) cancelAuthorization(clearError bool) {
	p.authorizationLock.Lock()
	task := p.authorizationTask
	p.authorizationTask = nil
	p.authorizationChallenge = nil
	if clearError {
		p.authorizationError = ""
		p.authorizationErrorStep = ""
	}
	p.authorizationLock.Unlock()
	if task != nil {
		// Python task.cancel() 等价语义：取消独立任务 ctx 终止在途 CLI 子进程，
		// 再等待 goroutine 收尾（不再持 stateLockMu 长时间阻塞）
		if task.cancel != nil {
			task.cancel()
		}
		_ = task.Err()
	}
}

// finishConfigInit config init 收尾（错误回写挑战状态）。
// Python: :786-806 _finish_config_init
func (p *PersonalContext) finishConfigInit(ctx context.Context, command *exec.Cmd, stdout io.ReadCloser, timeoutSeconds float64) error {
	err := waitProcessWithTimeout(ctx, command, stdout, timeoutSeconds)
	p.authorizationLock.Lock()
	defer p.authorizationLock.Unlock()
	if p.authorizationTask != nil {
		p.authorizationTask = nil
		p.authorizationChallenge = nil
		if err != nil {
			p.authorizationError = authorizationFailureText(authorizationFailedPrefix, err)
			p.authorizationErrorStep = authorizationStepConfigInit
		} else {
			p.authorizationError = ""
			p.authorizationErrorStep = ""
		}
	}
	return err
}

// authorizationExpiryMonotonic 过期时间换算单调时刻。
// Python: :322-331 _authorization_expiry_monotonic
func authorizationExpiryMonotonic(expiresAt string, now time.Time) time.Time {
	expires, err := time.Parse(time.RFC3339, strings.Replace(expiresAt, "Z", "+00:00", 1))
	if err != nil {
		return now.Add(600 * time.Second)
	}
	remaining := time.Until(expires)
	if remaining < time.Second {
		remaining = time.Second
	}
	return now.Add(remaining)
}

// authorizationFailureText 仅当错误来自自净化的错误链时附加底层原因。
// Python: :334-344 _authorization_failure_text
func authorizationFailureText(prefix string, err error) string {
	if baseErr, ok := err.(*exception.BaseError); ok {
		detail := feishuSafeCLIOutput(baseErr.Error())
		if detail != "" {
			return fmt.Sprintf("%s: %s", prefix, detail)
		}
	}
	return prefix
}

// authorizationResult 授权状态投影。Python: :347-404 _authorization_result
func authorizationResult(requiredScopes []string, grantedScopes map[string]bool, task *authorizationTask,
	challenge map[string]any, errMsg string, configured *bool, errorStep *string) map[string]any {
	verificationURL := ""
	expiresAt := ""
	authorizationStep := ""
	var state string
	var resultError any
	if task != nil && !task.Done() {
		state = "authorizing"
		if challenge != nil {
			if rawURL, ok := challenge["verification_url"].(string); ok {
				verificationURL = rawURL
			}
			if rawExpiry, ok := challenge["expires_at"].(string); ok {
				expiresAt = rawExpiry
			}
			if rawStep, ok := challenge["authorization_step"].(string); ok && authorizationSteps[rawStep] {
				authorizationStep = rawStep
			}
		}
		resultError = nil
	} else if errMsg != "" {
		state = "authorization_failed"
		if errorStep != nil && authorizationSteps[*errorStep] {
			authorizationStep = *errorStep
		}
		resultError = errMsg
	} else if scopesSubset(requiredScopes, grantedScopes) {
		state = "authorized"
		resultError = nil
	} else if len(grantedScopes) > 0 {
		state = "authorization_required"
		if configured != nil && *configured {
			authorizationStep = authorizationStepDeviceAuthorization
		} else {
			authorizationStep = authorizationStepConfigInit
		}
		resultError = nil
	} else {
		state = "not_authorized"
		if configured != nil {
			if *configured {
				authorizationStep = authorizationStepDeviceAuthorization
			} else {
				authorizationStep = authorizationStepConfigInit
			}
		}
		resultError = nil
	}
	return map[string]any{
		"provider":           "feishu",
		"state":              state,
		"authorization_step": anyString(authorizationStep),
		"verification_url":   anyString(verificationURL),
		"expires_at":         anyString(expiresAt),
		"error":              resultError,
	}
}

// scopesSubset required ⊆ granted 判定。
func scopesSubset(required []string, granted map[string]bool) bool {
	for _, scope := range required {
		if !granted[scope] {
			return false
		}
	}
	return true
}

// orString 首个非空字符串。
func orString(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// anyString 空串转 nil（Python None 三态）。
func anyString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// waitProcessWithTimeout 带超时的进程等待（asyncio.wait_for(communicate) 等价）。
func waitProcessWithTimeout(ctx context.Context, command *exec.Cmd, stdout io.ReadCloser, timeoutSeconds float64) error {
	done := make(chan error, 1)
	go func() {
		if stdout != nil {
			_, _ = io.Copy(io.Discard, stdout)
		}
		done <- command.Wait()
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		_ = command.Process.Kill()
		return ctx.Err()
	case <-time.After(time.Duration(timeoutSeconds * float64(time.Second))):
		_ = command.Process.Kill()
		return feishuFetchError("lark-cli config init timed out", nil)
	}
}
