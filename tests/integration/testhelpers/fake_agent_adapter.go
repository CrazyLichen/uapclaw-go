//go:build integration

package testhelpers

import (
	"context"

	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	schema2 "github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
)

// FakeAgentAdapter 集成测试用 AgentAdapter 全方法 no-op 桩（按方法嵌入覆盖）。
type FakeAgentAdapter struct{}

var _ adapter.AgentAdapter = (*FakeAgentAdapter)(nil)

// UnloadEquipmentIfLoaded no-op（测试桩）。
func (f *FakeAgentAdapter) UnloadEquipmentIfLoaded(kind, packageID string) error {
	return nil
}

// CreateInstance no-op（测试桩）。
func (f *FakeAgentAdapter) CreateInstance(ctx context.Context, config map[string]any, mode string, subMode string,
	agentDefinition map[string]any) error {
	return nil
}

// ReloadAgentConfig no-op（测试桩）。
func (f *FakeAgentAdapter) ReloadAgentConfig(ctx context.Context, configBase map[string]any, envOverrides map[string]any,
	targetSessionID string, reloadScopes []string) error {
	return nil
}

// ProcessMessageImpl no-op（测试桩）。
func (f *FakeAgentAdapter) ProcessMessageImpl(ctx context.Context, req *schema2.AgentRequest, inputs map[string]any) (*schema2.AgentResponse, error) {
	return nil, nil
}

// ProcessMessageStreamImpl no-op（测试桩）。
func (f *FakeAgentAdapter) ProcessMessageStreamImpl(ctx context.Context, req *schema2.AgentRequest, inputs map[string]any) (<-chan *schema2.AgentResponseChunk, error) {
	return nil, nil
}

// DeliverSessionInput no-op（测试桩）。
func (f *FakeAgentAdapter) DeliverSessionInput(ctx context.Context, req *schema2.AgentRequest, inputs map[string]any) (<-chan *schema2.AgentResponseChunk, error) {
	return nil, nil
}

// ProcessInterrupt no-op（测试桩）。
func (f *FakeAgentAdapter) ProcessInterrupt(ctx context.Context, req *schema2.AgentRequest) (*schema2.AgentResponse, error) {
	return nil, nil
}

// HandleUserAnswer no-op（测试桩）。
func (f *FakeAgentAdapter) HandleUserAnswer(ctx context.Context, req *schema2.AgentRequest) (*schema2.AgentResponse, error) {
	return nil, nil
}

// HandleHeartbeat no-op（测试桩）。
func (f *FakeAgentAdapter) HandleHeartbeat(ctx context.Context, req *schema2.AgentRequest) (*schema2.AgentResponse, error) {
	return nil, nil
}

// ReleaseSubagentRuntimeForSession no-op（测试桩）。
func (f *FakeAgentAdapter) ReleaseSubagentRuntimeForSession(sessionID, reason string) error {
	return nil
}

// Cleanup no-op（测试桩）。
func (f *FakeAgentAdapter) Cleanup() error {
	return nil
}

// HasSessionRuntime no-op（测试桩）。
func (f *FakeAgentAdapter) HasSessionRuntime(sessionID string) bool {
	return false
}

// CleanupSessionAdapter no-op（测试桩）。
func (f *FakeAgentAdapter) CleanupSessionAdapter(sessionID string) bool {
	return false
}

// Instance no-op（测试桩）。
func (f *FakeAgentAdapter) Instance() *harness.DeepAgent {
	return nil
}

// SwitchMode no-op（测试桩）。
func (f *FakeAgentAdapter) SwitchMode(ctx context.Context, sessionID, subMode string) error {
	return nil
}

// IsSessionScoped no-op（测试桩）。
func (f *FakeAgentAdapter) IsSessionScoped() bool {
	return false
}

// MarkAsSessionScoped no-op（测试桩）。
func (f *FakeAgentAdapter) MarkAsSessionScoped(sessionID string) {
}

// ConfigureProcessCliRun no-op（测试桩）。
func (f *FakeAgentAdapter) ConfigureProcessCliRun(ctx context.Context, maxTurns *int, hostTools []any) error {
	return nil
}

// TakeProcessCliRunOptions no-op（测试桩）。
func (f *FakeAgentAdapter) TakeProcessCliRunOptions() *adapter.ProcessCliRunOptions {
	return nil
}

// GetLiveSessionInstance no-op（测试桩）。
func (f *FakeAgentAdapter) GetLiveSessionInstance(sessionID string) *harness.DeepAgent {
	return nil
}

// StartInteraction no-op（测试桩）。
func (f *FakeAgentAdapter) StartInteraction(ctx context.Context, sessionID string) error {
	return nil
}

// HasActiveGoal no-op（测试桩）。
func (f *FakeAgentAdapter) HasActiveGoal(sessionID string) bool {
	return false
}

// DispatchGoalControl no-op（测试桩）。
func (f *FakeAgentAdapter) DispatchGoalControl(
	ctx context.Context, sessionID, action, objective string,
	overwriteConfirmed bool, tokenBudget, maxAttempts int,
) (map[string]any, error) {
	return nil, nil
}

// HandleSwarmflowReply no-op（测试桩）。
func (f *FakeAgentAdapter) HandleSwarmflowReply(ctx context.Context, req *schema2.AgentRequest) (*schema2.AgentResponse, error) {
	return nil, nil
}

// PendingInteractions no-op（测试桩）。
func (f *FakeAgentAdapter) PendingInteractions(sessionID string) ([]map[string]any, error) {
	return nil, nil
}

// EnsureInstance no-op（测试桩）。
func (f *FakeAgentAdapter) EnsureInstance(ctx context.Context) (*harness.DeepAgent, error) {
	return nil, nil
}

// EnsureLiveSessionInstance no-op（测试桩）。
func (f *FakeAgentAdapter) EnsureLiveSessionInstance(ctx context.Context, sessionID string) (*harness.DeepAgent, error) {
	return nil, nil
}

// PlanStateAccessor no-op（测试桩）。
func (f *FakeAgentAdapter) PlanStateAccessor() schema2.PlanStateAccessor {
	return nil
}

// CompressContext no-op（测试桩）。
func (f *FakeAgentAdapter) CompressContext(ctx context.Context, sessionID string, session sessioninterfaces.SessionFacade, returnState bool) (map[string]any, error) {
	return nil, nil
}

// GetContextUsage no-op（测试桩）。
func (f *FakeAgentAdapter) GetContextUsage(ctx context.Context, sessionID string) (map[string]any, error) {
	return nil, nil
}

// GenerateRecap no-op（测试桩）。
func (f *FakeAgentAdapter) GenerateRecap(ctx context.Context, sessionID string) (map[string]any, error) {
	return nil, nil
}

// TryStartDreaming no-op（测试桩）。
func (f *FakeAgentAdapter) TryStartDreaming(ctx context.Context, busyChecker func() bool) error {
	return nil
}

// TryStopDreaming no-op（测试桩）。
func (f *FakeAgentAdapter) TryStopDreaming(ctx context.Context) error {
	return nil
}

// AbortOnGatewayDisconnect no-op（测试桩）。
func (f *FakeAgentAdapter) AbortOnGatewayDisconnect(ctx context.Context) {
}
