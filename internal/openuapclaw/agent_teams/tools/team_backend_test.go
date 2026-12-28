package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/fsm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/messager"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/models"
	atschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/tools/database"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ──────────────────────────── 枚举 ────────────────────────────

// ──────────────────────────── 常量 ────────────────────────────

// ──────────────────────────── 全局变量 ────────────────────────────

// ──────────────────────────── 导出函数 ────────────────────────────

// newTestAgentCard 创建测试用 AgentCard（对齐 Python: AgentCard(id=..., name=..., description=...)）。
func newTestAgentCard(id, name, desc string) *agentschema.AgentCard {
	return agentschema.NewAgentCard(
		agentschema.WithAgentID(id),
		agentschema.WithAgentName(name),
		agentschema.WithAgentDescription(desc),
	)
}

// newTestMessager 创建测试用的 Messager。
func newTestMessager() messager.Messager {
	return messager.NewInProcessMessager(atschema.NewMessagerTransportConfig())
}

// newTestTeamBackend 创建测试用的 TeamBackend。
func newTestTeamBackend() *TeamBackend {
	db := database.NewInMemoryTeamDatabase()
	msg := newTestMessager()
	return NewTeamBackend("test-team", "leader", true, db, msg)
}

// newTestTeamBackendWithOptions 创建带选项的测试 TeamBackend。
func newTestTeamBackendWithOptions(opts ...TeamBackendOption) *TeamBackend {
	db := database.NewInMemoryTeamDatabase()
	msg := newTestMessager()
	return NewTeamBackend("test-team", "leader", true, db, msg, opts...)
}

// TestNewTeamBackend 测试构造函数 + Functional Options。
func TestNewTeamBackend(t *testing.T) {
	tb := newTestTeamBackend()
	if tb.TeamName() != "test-team" {
		t.Errorf("TeamName() = %q, want %q", tb.TeamName(), "test-team")
	}
	if tb.MemberName() != "leader" {
		t.Errorf("MemberName() = %q, want %q", tb.MemberName(), "leader")
	}
	if !tb.IsLeader() {
		t.Error("IsLeader() = false, want true")
	}
	if tb.LeaderMemberName() != "leader" {
		t.Errorf("LeaderMemberName() = %q, want %q", tb.LeaderMemberName(), "leader")
	}
	if tb.DB() == nil {
		t.Error("DB() = nil, want non-nil")
	}
	if tb.TaskManager() == nil {
		t.Error("TaskManager() = nil, want non-nil")
	}
	if tb.MessageManager() == nil {
		t.Error("MessageManager() = nil, want non-nil")
	}
}

// TestNewTeamBackend_WithOptions 测试 Functional Options。
func TestNewTeamBackend_WithOptions(t *testing.T) {
	tb := newTestTeamBackendWithOptions(
		WithLeaderMemberName("custom_leader"),
		WithTeammateMode("predefined"),
		WithEnableHITT(true),
	)
	if tb.LeaderMemberName() != "custom_leader" {
		t.Errorf("LeaderMemberName() = %q, want %q", tb.LeaderMemberName(), "custom_leader")
	}
	if !tb.HITTEnabled() {
		t.Error("HITTEnabled() = false, want true")
	}
}

// TestSpawnMember 测试正常创建成员。
func TestSpawnMember(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	result := tb.SpawnMember(ctx, "teammate1", "Teammate 1", newTestAgentCard("card1", "Teammate 1", "desc"), string(atschema.TeamRoleTeammate), "desc", "prompt", "")
	if !result.OK {
		t.Fatalf("SpawnMember() = %v, want OK", result)
	}

	// 验证成员已创建
	member, err := tb.GetMember(ctx, "teammate1")
	if err != nil {
		t.Fatalf("GetMember() error = %v", err)
	}
	if member == nil {
		t.Fatal("GetMember() = nil, want non-nil")
	}
	if member.MemberName != "teammate1" {
		t.Errorf("MemberName = %q, want %q", member.MemberName, "teammate1")
	}
}

// TestSpawnMember_已存在 测试重复创建。
func TestSpawnMember_已存在(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.SpawnMember(ctx, "teammate1", "Teammate 1", nil, string(atschema.TeamRoleTeammate), "", "", "")
	result := tb.SpawnMember(ctx, "teammate1", "Teammate 1", nil, string(atschema.TeamRoleTeammate), "", "", "")
	if result.OK {
		t.Error("SpawnMember() 第二次应返回 fail")
	}
}

// TestSpawnMember_HITT缓存写透 测试 HUMAN_AGENT 角色写入缓存。
func TestSpawnMember_HITT缓存写透(t *testing.T) {
	tb := newTestTeamBackendWithOptions(WithEnableHITT(true))
	ctx := context.Background()

	result := tb.SpawnMember(ctx, "human1", "Human 1", nil, string(atschema.TeamRoleHumanAgent), "", "", "")
	if !result.OK {
		t.Fatalf("SpawnMember() = %v, want OK", result)
	}
	if !tb.IsHumanAgent("human1") {
		t.Error("IsHumanAgent('human1') = false, want true")
	}
}

// TestListMembers 测试列出成员（排除自身）。
func TestListMembers(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	// 先创建团队和 leader
	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)

	// 添加成员
	tb.SpawnMember(ctx, "teammate1", "T1", nil, string(atschema.TeamRoleTeammate), "", "", "")
	tb.SpawnMember(ctx, "teammate2", "T2", nil, string(atschema.TeamRoleTeammate), "", "", "")

	members, err := tb.ListMembers(ctx)
	if err != nil {
		t.Fatalf("ListMembers() error = %v", err)
	}
	// 排除自身（leader），应只有 teammate1 和 teammate2
	if len(members) != 2 {
		t.Errorf("ListMembers() count = %d, want 2", len(members))
	}
}

// TestBuildTeam 测试完整构建流程。
func TestBuildTeam(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	outcome, err := tb.BuildTeam(ctx, "Test Team", "description", "Leader", "leader desc", nil, nil)
	_ = outcome
	if err != nil {
		t.Fatalf("BuildTeam() error = %v", err)
	}

	// 验证团队已创建
	team, err := tb.GetTeamInfo(ctx)
	if err != nil {
		t.Fatalf("GetTeamInfo() error = %v", err)
	}
	if team == nil {
		t.Fatal("GetTeamInfo() = nil, want non-nil")
	}

	// 验证 Leader 已注册
	leader, err := tb.GetMember(ctx, "leader")
	if err != nil {
		t.Fatalf("GetMember(leader) error = %v", err)
	}
	if leader == nil {
		t.Fatal("GetMember(leader) = nil, want non-nil")
	}
	if leader.Status != string(atschema.MemberStatusBusy) {
		t.Errorf("Leader status = %q, want %q", leader.Status, atschema.MemberStatusBusy)
	}
}

// TestBuildTeam_HITT天花板 测试 spec 天花板。
func TestBuildTeam_HITT天花板(t *testing.T) {
	// spec_enable_hitt=false, 但 enable_hitt=true → 应报错
	tb := newTestTeamBackend() // 默认 HITT 未启用
	ctx := context.Background()

	enableHITT := true
	outcome, err := tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", &enableHITT, nil)
	_ = outcome
	if err != ErrHITTConfigInvalid {
		t.Errorf("BuildTeam() error = %v, want ErrHITTConfigInvalid", err)
	}
}

// TestBuildTeam_预定义成员 测试预定义成员创建。
func TestBuildTeam_预定义成员(t *testing.T) {
	predefined := []atschema.TeamMemberSpec{
		{MemberName: "teammate1", DisplayName: "T1", RoleType: atschema.TeamRoleTeammate, Persona: "p1"},
		{MemberName: "teammate2", DisplayName: "T2", RoleType: atschema.TeamRoleTeammate, Persona: "p2"},
	}
	tb := newTestTeamBackendWithOptions(WithPredefinedMembers(predefined))
	ctx := context.Background()

	outcome, err := tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	_ = outcome
	if err != nil {
		t.Fatalf("BuildTeam() error = %v", err)
	}

	// 验证预定义成员已创建
	m1, _ := tb.GetMember(ctx, "teammate1")
	if m1 == nil {
		t.Error("teammate1 未创建")
	}
	m2, _ := tb.GetMember(ctx, "teammate2")
	if m2 == nil {
		t.Error("teammate2 未创建")
	}
}

// TestCleanTeam 测试清理团队。
func TestCleanTeam(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)

	// 有活跃成员（leader 是 BUSY，但跳过 self，所以只有非 self 成员算活跃）→ 应返回 false
	ok, err := tb.CleanTeam(ctx)
	if err != nil {
		t.Fatalf("CleanTeam() error = %v", err)
	}
	// leader 被跳过，没有其他成员，所以应该返回 true
	if !ok {
		t.Error("CleanTeam() = false（leader 被跳过，无其他活跃成员），应返回 true")
	}
}

// TestForceCleanTeam 测试强制清理团队。
func TestForceCleanTeam(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)

	// 强制清理（含关闭成员）
	ok, err := tb.ForceCleanTeam(ctx, true)
	if err != nil {
		t.Fatalf("ForceCleanTeam() error = %v", err)
	}
	if !ok {
		t.Error("ForceCleanTeam() = false, want true")
	}
}

// TestShutdownMember 测试关闭成员。
func TestShutdownMember(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	tb.SpawnMember(ctx, "teammate1", "T1", nil, string(atschema.TeamRoleTeammate), "", "", "")
	// 先启动成员
	tb.db.Member().UpdateMemberStatus(ctx, "teammate1", tb.TeamName(), string(atschema.MemberStatusReady))

	result := tb.ShutdownMember(ctx, "teammate1")
	if !result.OK {
		t.Fatalf("ShutdownMember() = %v, want OK", result)
	}
}

// TestShutdownMember_不存在 测试关闭不存在的成员。
func TestShutdownMember_不存在(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	result := tb.ShutdownMember(ctx, "nonexistent")
	if result.OK {
		t.Error("ShutdownMember(不存在) = OK, want fail")
	}
}

// TestShutdownMember_已终态 测试关闭已终态成员（幂等返回 success，对齐 Python）。
func TestShutdownMember_已终态(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	tb.SpawnMember(ctx, "teammate1", "T1", nil, string(atschema.TeamRoleTeammate), "", "", "")
	tb.db.Member().UpdateMemberStatus(ctx, "teammate1", tb.TeamName(), string(atschema.MemberStatusShutdown))

	result := tb.ShutdownMember(ctx, "teammate1")
	if !result.OK {
		t.Error("ShutdownMember(已终态) should return success (idempotent, aligns with Python)")
	}
}

// TestCancelMember 测试取消成员。
func TestCancelMember(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	tb.SpawnMember(ctx, "teammate1", "T1", nil, string(atschema.TeamRoleTeammate), "", "", "")
	tb.db.Member().UpdateMemberStatus(ctx, "teammate1", tb.TeamName(), string(atschema.MemberStatusReady))

	result := tb.CancelMember(ctx, "teammate1")
	if !result.OK {
		t.Fatalf("CancelMember() = %v, want OK", result)
	}
}

// TestStartup 测试启动所有 UNSTARTED 成员。
func TestStartup(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	tb.SpawnMember(ctx, "teammate1", "T1", nil, string(atschema.TeamRoleTeammate), "", "", "")
	tb.SpawnMember(ctx, "teammate2", "T2", nil, string(atschema.TeamRoleTeammate), "", "", "")

	started, err := tb.Startup(ctx, nil, false)
	if err != nil {
		t.Fatalf("Startup() error = %v", err)
	}
	if len(started) != 2 {
		t.Errorf("Startup() count = %d, want 2", len(started))
	}
}

// TestStartupMember 测试 CAS 启动单个成员。
func TestStartupMember(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	tb.SpawnMember(ctx, "teammate1", "T1", nil, string(atschema.TeamRoleTeammate), "", "", "")

	ok, err := tb.StartupMember(ctx, "teammate1", nil)
	if err != nil {
		t.Fatalf("StartupMember() error = %v", err)
	}
	if !ok {
		t.Error("StartupMember() = false, want true")
	}
}

// TestStartupMember_回调失败回滚 测试 onCreated 失败时回滚到 UNSTARTED。
// Python: startup_member 中 _spawn_and_publish 失败 → 回滚 STARTING→UNSTARTED
func TestStartupMember_回调失败回滚(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	tb.SpawnMember(ctx, "teammate1", "T1", nil, string(atschema.TeamRoleTeammate), "", "", "")

	errOnCreated := errors.New("spawn failed")
	ok, err := tb.StartupMember(ctx, "teammate1", func(ctx context.Context, memberName string) error {
		return errOnCreated
	})
	if err == nil {
		t.Fatal("StartupMember() 应返回错误")
	}
	if ok {
		t.Error("StartupMember() = true, want false on error")
	}
	// 验证回滚：成员应回到 UNSTARTED
	member, _ := tb.GetMember(ctx, "teammate1")
	if member == nil {
		t.Fatal("回滚后成员不应为 nil")
	}
	if member.Status != string(atschema.MemberStatusUnstarted) {
		t.Errorf("回滚后成员状态 = %s, want unstarted", member.Status)
	}
}

// TestSpawnAndPublish 测试 spawnAndPublish 内部方法。
// Python: _spawn_and_publish(member_name, on_created)
func TestSpawnAndPublish(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()
	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)

	var called bool
	onCreated := func(ctx context.Context, memberName string) error {
		called = true
		return nil
	}

	err := tb.spawnAndPublish(ctx, "leader", onCreated)
	if err != nil {
		t.Fatalf("spawnAndPublish() error = %v", err)
	}
	if !called {
		t.Error("onCreated 未被调用")
	}
}

// TestSpawnAndPublish_nil回调 测试 onCreated 为 nil 时跳过回调。
func TestSpawnAndPublish_nil回调(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()
	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)

	err := tb.spawnAndPublish(ctx, "leader", nil)
	if err != nil {
		t.Fatalf("spawnAndPublish(nil) error = %v", err)
	}
}

// TestHITTEnabled 测试 HITT 能力开关。
func TestHITTEnabled(t *testing.T) {
	tb := newTestTeamBackend()
	if tb.HITTEnabled() {
		t.Error("HITTEnabled() = true（默认未启用），want false")
	}

	tb2 := newTestTeamBackendWithOptions(WithEnableHITT(true))
	if !tb2.HITTEnabled() {
		t.Error("HITTEnabled() = false（WithEnableHITT(true)），want true")
	}
}

// TestHumanAgentNames 测试 HITT 名册。
func TestHumanAgentNames(t *testing.T) {
	tb := newTestTeamBackendWithOptions(WithEnableHITT(true))
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	tb.SpawnHumanAgent(ctx, "human1", "Human 1", "", "")
	tb.SpawnHumanAgent(ctx, "human2", "Human 2", "", "")

	names := tb.HumanAgentNames()
	if len(names) != 2 {
		t.Errorf("HumanAgentNames() count = %d, want 2", len(names))
	}
}

// TestIsHumanAgent 测试 human-agent 判断。
func TestIsHumanAgent(t *testing.T) {
	tb := newTestTeamBackendWithOptions(WithEnableHITT(true))
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	tb.SpawnHumanAgent(ctx, "human1", "Human 1", "", "")

	if !tb.IsHumanAgent("human1") {
		t.Error("IsHumanAgent('human1') = false, want true")
	}
	if tb.IsHumanAgent("leader") {
		t.Error("IsHumanAgent('leader') = true, want false")
	}
}

// TestRegisterHumanAgentInbound 测试注册/清除 inbound 回调。
func TestRegisterHumanAgentInbound(t *testing.T) {
	tb := newTestTeamBackendWithOptions(WithEnableHITT(true))
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	tb.SpawnHumanAgent(ctx, "human1", "Human 1", "", "")

	// 注册回调
	cb := func(ctx context.Context, memberName string, payload any) error { return nil }
	err := tb.RegisterHumanAgentInbound(ctx, "human1", cb)
	if err != nil {
		t.Fatalf("RegisterHumanAgentInbound() error = %v", err)
	}

	// 获取回调
	got := tb.GetHumanAgentInbound("human1")
	if got == nil {
		t.Error("GetHumanAgentInbound('human1') = nil, want non-nil")
	}

	// 清除回调
	err = tb.RegisterHumanAgentInbound(ctx, "human1", nil)
	if err != nil {
		t.Fatalf("RegisterHumanAgentInbound(nil) error = %v", err)
	}
	got = tb.GetHumanAgentInbound("human1")
	if got != nil {
		t.Error("GetHumanAgentInbound('human1') after clear = non-nil, want nil")
	}
}

// TestRegisterHumanAgentInbound_未知成员 测试注册到未知成员。
func TestRegisterHumanAgentInbound_未知成员(t *testing.T) {
	tb := newTestTeamBackendWithOptions(WithEnableHITT(true))
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)

	cb := func(ctx context.Context, memberName string, payload any) error { return nil }
	err := tb.RegisterHumanAgentInbound(ctx, "unknown", cb)
	if err == nil {
		t.Error("RegisterHumanAgentInbound(未知成员) = nil, want error")
	}
}

// TestRefreshHumanAgentRoster 测试从 DB 重建名册。
func TestRefreshHumanAgentRoster(t *testing.T) {
	tb := newTestTeamBackendWithOptions(WithEnableHITT(true))
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	tb.SpawnHumanAgent(ctx, "human1", "Human 1", "", "")

	// 刷新后应仍能识别
	tb.RefreshHumanAgentRoster(ctx)
	if !tb.IsHumanAgent("human1") {
		t.Error("IsHumanAgent('human1') after refresh = false, want true")
	}
}

// TestRegisterCleanupPath 测试注册清理路径。
func TestRegisterCleanupPath(t *testing.T) {
	tb := newTestTeamBackend()
	tb.RegisterCleanupPath("/tmp/test-cleanup")
	tb.RegisterCleanupPath("/tmp/test-cleanup") // 去重
	tb.RegisterCleanupPath("")                  // 空路径忽略

	if len(tb.cleanupPaths) != 1 {
		t.Errorf("cleanupPaths count = %d, want 1", len(tb.cleanupPaths))
	}
}

// TestRemoveCleanupPaths 测试清理路径删除。
func TestRemoveCleanupPaths(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	// 创建临时目录
	tmpDir := t.TempDir()
	tb.RegisterCleanupPath(tmpDir)

	// 清理
	tb.RemoveCleanupPaths(ctx)

	if len(tb.cleanupPaths) != 0 {
		t.Errorf("cleanupPaths count after remove = %d, want 0", len(tb.cleanupPaths))
	}
}

// TestCancelTask 测试取消任务。
func TestCancelTask(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)

	// 创建任务
	_, err := tb.taskManager.Add(ctx, "Test Task", "desc")
	if err != nil {
		t.Fatalf("Add() error = %v", err)
	}
	// 获取任务 ID
	tasks, _ := tb.taskManager.ListTasks(ctx, "")
	if len(tasks) == 0 {
		t.Fatal("No tasks created")
	}
	taskID := tasks[0].TaskID

	result := tb.CancelTask(ctx, taskID)
	if !result.OK {
		t.Errorf("CancelTask() = %v, want OK", result)
	}
}

// TestCancelAllTasks 测试批量取消任务。
func TestCancelAllTasks(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)

	tb.taskManager.Add(ctx, "Task 1", "desc")
	tb.taskManager.Add(ctx, "Task 2", "desc")

	count, err := tb.CancelAllTasks(ctx, nil)
	if err != nil {
		t.Errorf("CancelAllTasks() 返回错误: %v", err)
	}
	if count != 2 {
		t.Errorf("CancelAllTasks() = %d, want 2", count)
	}
}

// TestApprovePlan 测试审批计划。
func TestApprovePlan(t *testing.T) {
	planDir := t.TempDir()
	tb := newTestTeamBackendWithOptions(WithPlanStorageDir(planDir))
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)

	// 创建任务（不预 Claim：condition-named 状态机下审批只从 PLANNING 出发，
	// PENDING 由 submit_plan 预留进计划闸——对齐 Python submit_plan L60-66）
	task, _ := tb.taskManager.Add(ctx, "Plan Task", "desc")
	// 设置成员为 PLAN_MODE
	memDB := tb.DB().(*database.InMemoryTeamDatabase)
	memDB.SetMemberMode("leader", tb.TeamName(), "plan_mode")
	// 创建计划文件
	planFile := planDir + "/plan.md"
	os.WriteFile(planFile, []byte("# Plan"), 0644)
	// 提交计划
	plan, err := tb.taskManager.SubmitPlan(ctx, task.TaskID, planFile, "tool-call-1")
	if err != nil {
		t.Fatalf("SubmitPlan() error = %v", err)
	}

	result := tb.ApprovePlan(ctx, plan.PlanID)
	if !result.OK {
		t.Errorf("ApprovePlan() = %v, want OK", result)
	}
}

// TestApproveTool 测试审批工具调用（需成员存在）。
func TestApproveTool(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	tb.SpawnMember(ctx, "teammate1", "T1", nil, string(atschema.TeamRoleTeammate), "", "", "")

	result := tb.ApproveTool(ctx, "teammate1", "tool-call-1", true, "ok", false)
	if !result.OK {
		t.Errorf("ApproveTool() = %v, want OK", result)
	}

	// 成员不存在应返回 fail
	result = tb.ApproveTool(ctx, "nonexistent", "tool-call-2", true, "", false)
	if result.OK {
		t.Error("ApproveTool(nonexistent) should fail")
	}
}

// TestGetTeamInfo 测试获取团队信息。
func TestGetTeamInfo(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "description", "Leader", "leader desc", nil, nil)

	team, err := tb.GetTeamInfo(ctx)
	if err != nil {
		t.Fatalf("GetTeamInfo() error = %v", err)
	}
	if team == nil {
		t.Fatal("GetTeamInfo() = nil, want non-nil")
	}
	if team.TeamName != "test-team" {
		t.Errorf("TeamName = %q, want %q", team.TeamName, "test-team")
	}
}

// TestGetTeamUpdatedAt 测试获取团队更新时间。
func TestGetTeamUpdatedAt(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)

	ts := tb.GetTeamUpdatedAt(ctx)
	// 内存数据库时间戳可能为 0
	_ = ts
}

// TestGetMembersMaxUpdatedAt 测试获取成员最大更新时间。
func TestGetMembersMaxUpdatedAt(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)

	ts := tb.GetMembersMaxUpdatedAt(ctx)
	_ = ts
}

// TestHumanAgentNames_Concurrent 测试并发读写 HITT 缓存。
func TestHumanAgentNames_Concurrent(t *testing.T) {
	tb := newTestTeamBackendWithOptions(WithEnableHITT(true))
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)

	var wg sync.WaitGroup
	// 并发写入
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := "human_" + string(rune('0'+i))
			tb.SpawnHumanAgent(ctx, name, name, "", "")
		}(i)
	}
	// 并发读取
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = tb.HumanAgentNames()
			_ = tb.HITTEnabled()
			_ = tb.IsHumanAgent("human_0")
		}()
	}
	wg.Wait()

	// 验证最终状态
	names := tb.HumanAgentNames()
	if len(names) != 10 {
		t.Errorf("HumanAgentNames() count = %d, want 10", len(names))
	}
}

// TestSpawnHumanAgent_HITT未启用 测试 HITT 未启用时创建 human-agent。
func TestSpawnHumanAgent_HITT未启用(t *testing.T) {
	tb := newTestTeamBackend() // 默认 HITT 未启用
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)

	result := tb.SpawnHumanAgent(ctx, "human1", "Human 1", "", "")
	if result.OK {
		t.Error("SpawnHumanAgent(HITT未启用) = OK, want fail")
	}
}

// TestOnTeamBuiltCallback 测试 BuildTeam 回调。
func TestOnTeamBuiltCallback(t *testing.T) {
	called := false
	tb := newTestTeamBackendWithOptions(WithOnTeamBuilt(func(ctx context.Context) error {
		called = true
		return nil
	}))
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	if !called {
		t.Error("onTeamBuilt callback was not called")
	}
}

// TestOnTeamCleanedCallback 测试 CleanTeam 回调。
func TestOnTeamCleanedCallback(t *testing.T) {
	called := false
	tb := newTestTeamBackendWithOptions(WithOnTeamCleaned(func(ctx context.Context) error {
		called = true
		return nil
	}))
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	// 关闭所有成员（BUSY → SHUTDOWN_REQUESTED → SHUTDOWN）
	tb.db.Member().UpdateMemberStatus(ctx, "leader", tb.TeamName(), string(atschema.MemberStatusShutdownRequested))
	tb.db.Member().UpdateMemberStatus(ctx, "leader", tb.TeamName(), string(atschema.MemberStatusShutdown))

	tb.CleanTeam(ctx)
	if !called {
		t.Error("onTeamCleaned callback was not called")
	}
}

// TestIsTeamCompleted_未完成 测试团队未完成。
func TestIsTeamCompleted_未完成(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)

	// 有活跃任务 → 未完成
	snapshot, err := tb.IsTeamCompleted(ctx)
	if err != nil {
		t.Fatalf("IsTeamCompleted() error = %v", err)
	}
	if snapshot != nil {
		t.Error("IsTeamCompleted() = non-nil（有活跃成员），want nil")
	}
}

// TestIsTeamCompleted_已完成 测试团队完成。
func TestIsTeamCompleted_已完成(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)

	// 创建一个终态任务（对齐 Python: if not tasks: return None — 无任务时无法判定完成）
	tb.db.Task().CreateTask(ctx, &database.TeamTaskBase{
		TaskID:   "task-1",
		TeamName: tb.TeamName(),
		Title:    "测试任务",
		Status:   string(atschema.TaskStatusCompleted),
	})

	// 关闭所有成员
	tb.db.Member().UpdateMemberStatus(ctx, "leader", tb.TeamName(), string(atschema.MemberStatusShutdownRequested))
	tb.db.Member().UpdateMemberStatus(ctx, "leader", tb.TeamName(), string(atschema.MemberStatusShutdown))

	snapshot, err := tb.IsTeamCompleted(ctx)
	if err != nil {
		t.Fatalf("IsTeamCompleted() error = %v", err)
	}
	if snapshot == nil {
		t.Error("IsTeamCompleted() = nil（所有任务终态+所有成员已终态），want non-nil")
	}
}

// TestWithModelConfigAllocator 测试模型分配回调。
func TestWithModelConfigAllocator(t *testing.T) {
	called := false
	allocator := func(modelName string, opts ...models.AllocateOption) *models.Allocation {
		called = true
		return nil
	}
	tb := newTestTeamBackendWithOptions(WithModelConfigAllocator(allocator))
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	tb.SpawnMember(ctx, "teammate1", "T1", nil, string(atschema.TeamRoleTeammate), "", "", "qwen-max")

	if !called {
		t.Error("modelConfigAllocator was not called")
	}
}

// TestWithLeaderAllocation 测试 Leader 模型分配。
func TestWithLeaderAllocation(t *testing.T) {
	tb := newTestTeamBackendWithOptions(WithLeaderAllocation(&models.Allocation{
		Entry:      models.ModelPoolEntry{ModelName: "qwen-max"},
		GroupIndex: 0,
	}))
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)

	// 验证 Leader 的 options 里带 model_ref
	leader, _ := tb.GetMember(ctx, "leader")
	if leader == nil {
		t.Fatal("Leader not found")
	}
	if database.GetMemberModelRef(leader) == nil {
		t.Error("Leader options.model_ref is nil, want non-nil")
	}
}

// TestWithPlanID 测试计划 ID。
func TestWithPlanID(t *testing.T) {
	tb := newTestTeamBackendWithOptions(WithPlanID("plan-123"))
	if tb.taskManager == nil {
		t.Error("taskManager is nil")
	}
	_ = tb.taskManager // 验证不为 nil
}

// TestBuildTeam_HITT启用 测试 HITT 启用时的构建。
func TestBuildTeam_HITT启用(t *testing.T) {
	predefined := []atschema.TeamMemberSpec{
		{MemberName: "human1", DisplayName: "Human 1", RoleType: atschema.TeamRoleHumanAgent, PromptHint: "You are a human agent"},
	}
	tb := newTestTeamBackendWithOptions(
		WithEnableHITT(true),
		WithPredefinedMembers(predefined),
	)
	ctx := context.Background()

	outcome, err := tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	_ = outcome
	if err != nil {
		t.Fatalf("BuildTeam() error = %v", err)
	}

	// 验证 human-agent 已创建
	if !tb.IsHumanAgent("human1") {
		t.Error("IsHumanAgent('human1') = false, want true")
	}
}

// TestBuildTeam_HITT未启用但有预定义HumanAgent 测试 HITT 未启用时跳过预定义 human-agent。
func TestBuildTeam_HITT未启用但有预定义HumanAgent(t *testing.T) {
	predefined := []atschema.TeamMemberSpec{
		{MemberName: "human1", DisplayName: "Human 1", RoleType: atschema.TeamRoleHumanAgent, PromptHint: "You are a human agent"},
	}
	tb := newTestTeamBackendWithOptions(WithPredefinedMembers(predefined))
	ctx := context.Background()

	outcome, err := tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	_ = outcome
	if err != nil {
		t.Fatalf("BuildTeam() error = %v", err)
	}

	// human-agent 未创建
	if tb.IsHumanAgent("human1") {
		t.Error("IsHumanAgent('human1') = true（HITT 未启用），want false")
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// TestCancelMember_Busy 成员取消时重置 CLAIMED 任务
func TestCancelMember_Busy(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	tb.SpawnMember(ctx, "teammate1", "T1", nil, string(atschema.TeamRoleTeammate), "", "", "")
	tb.db.Member().UpdateMemberStatus(ctx, "teammate1", tb.TeamName(), string(atschema.MemberStatusReady))

	// 创建任务并让 teammate1 认领
	tb.taskManager.Add(ctx, "测试任务", "内容")
	pendingTasks, _ := tb.taskManager.GetClaimableTasks(ctx)
	if len(pendingTasks) > 0 {
		_, _ = tb.taskManager.Claim(ctx, pendingTasks[0].TaskID)
	}

	// 设为 BUSY
	tb.db.Member().UpdateMemberStatus(ctx, "teammate1", tb.TeamName(), string(atschema.MemberStatusBusy))

	result := tb.CancelMember(ctx, "teammate1")
	if !result.OK {
		t.Fatalf("CancelMember(BUSY) = %v, want OK", result)
	}
}

// TestWithForce_WithApproved_WithFeedback 测试 Option 构造函数
func TestWithForce_WithApproved_WithFeedback(t *testing.T) {
	// WithForce 强制模式
	shutdownCfg := &shutdownConfig{}
	WithForce(true)(shutdownCfg)
	if !shutdownCfg.force {
		t.Error("WithForce(true) 应设置 force=true")
	}

	// WithApproved 已批准
	approveCfg := &approvePlanConfig{}
	WithApproved(false)(approveCfg)
	if approveCfg.approved {
		t.Error("WithApproved(false) 应设置 approved=false")
	}

	// WithFeedback 带反馈
	feedbackCfg := &approvePlanConfig{}
	WithFeedback("needs revision")(feedbackCfg)
	if feedbackCfg.feedback != "needs revision" {
		t.Error("WithFeedback 应设置 feedback")
	}
}

// TestCancelTask_有Assignee 测试取消有认领人的任务
func TestCancelTask_有Assignee(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	tb.SpawnMember(ctx, "teammate1", "T1", nil, string(atschema.TeamRoleTeammate), "", "", "")

	task, _ := tb.taskManager.Add(ctx, "可取消任务", "内容")
	_, _ = tb.taskManager.Claim(ctx, task.TaskID)

	result := tb.CancelTask(ctx, task.TaskID)
	if !result.OK {
		t.Errorf("CancelTask() = %v, want OK", result)
	}
}

// TestApprovePlan_通过Backend 测试通过 TeamBackend 审批计划
func TestApprovePlan_通过Backend(t *testing.T) {
	// 计划提交流需真实 plansDir（空 plansDir 已被 writePlanIndex 守卫拒绝）
	tb := newTestTeamBackendWithOptions(WithPlanStorageDir(t.TempDir()))
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	tb.SpawnMember(ctx, "teammate1", "T1", nil, string(atschema.TeamRoleTeammate), "", "", "")
	// 设为 plan_mode（InMemory 特有方法）
	if imDB, ok := tb.db.(*database.InMemoryTeamDatabase); ok {
		imDB.SetMemberMode("teammate1", tb.TeamName(), "plan_mode")
	} else {
		t.Skip("需要 InMemoryTeamDatabase")
	}

	task, _ := tb.taskManager.Add(ctx, "计划任务", "内容")

	planFile := filepath.Join(t.TempDir(), "plan.md")
	os.WriteFile(planFile, []byte("# 计划"), 0o644)

	// 用 teammate1 的 taskManager 提交计划
	teammateTM := NewTeamTaskManager(tb.db, tb.TeamName(), "teammate1", nil, nil,
		tb.taskManager.plansDir, tb.taskManager.teamPlanID, tb.taskManager.leaderMemberName)
	record, err := teammateTM.SubmitPlan(ctx, task.TaskID, planFile, "call_1")
	if err != nil {
		t.Fatalf("SubmitPlan 返回错误: %v", err)
	}

	// 通过 Backend 审批
	result := tb.ApprovePlan(ctx, record.PlanID, WithApproved(true))
	if !result.OK {
		t.Errorf("ApprovePlan(通过) = %v, want OK", result)
	}
}

// TestCleanTeam_有活跃成员 有活跃成员时无法清理
func TestCleanTeam_有活跃成员(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	tb.SpawnMember(ctx, "teammate1", "T1", nil, string(atschema.TeamRoleTeammate), "", "", "")
	tb.db.Member().UpdateMemberStatus(ctx, "teammate1", tb.TeamName(), string(atschema.MemberStatusReady))

	// 成员非 SHUTDOWN → CleanTeam 应返回 false
	cleaned, err := tb.CleanTeam(ctx)
	if err != nil {
		t.Fatalf("CleanTeam 返回错误: %v", err)
	}
	if cleaned {
		t.Error("有活跃成员时 CleanTeam 应返回 false")
	}
}

// TestCleanTeam_清理前回调失败中止 回调失败时返回 false 且不删团队行。
func TestCleanTeam_清理前回调失败中止(t *testing.T) {
	beforeErr := errors.New("worktree finalize failed")
	tb := newTestTeamBackendWithOptions(WithOnBeforeTeamCleaned(func(context.Context) error { return beforeErr }))
	ctx := context.Background()
	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	cleaned, err := tb.CleanTeam(ctx)
	if err != nil {
		t.Fatalf("CleanTeam 返回错误: %v", err)
	}
	if cleaned {
		t.Error("on_before_team_cleaned 失败时 CleanTeam 应返回 false")
	}
}

// TestCleanTeam_清理前回调先于删除 回调被调用后团队行才删除。
func TestCleanTeam_清理前回调先于删除(t *testing.T) {
	called := false
	tb := newTestTeamBackendWithOptions(WithOnBeforeTeamCleaned(func(context.Context) error {
		called = true
		return nil
	}))
	ctx := context.Background()
	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	cleaned, err := tb.CleanTeam(ctx)
	if err != nil {
		t.Fatalf("CleanTeam 返回错误: %v", err)
	}
	if !cleaned || !called {
		t.Errorf("CleanTeam 应成功且调用清理前回调（cleaned=%v called=%v）", cleaned, called)
	}
}

// TestCleanTeam_所有成员已关闭 所有成员 SHUTDOWN 后可清理
func TestCleanTeam_所有成员已关闭(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	tb.SpawnMember(ctx, "teammate1", "T1", nil, string(atschema.TeamRoleTeammate), "", "", "")
	// 将成员设为 SHUTDOWN
	tb.db.Member().UpdateMemberStatus(ctx, "teammate1", tb.TeamName(), string(atschema.MemberStatusShutdown))

	cleaned, err := tb.CleanTeam(ctx)
	if err != nil {
		t.Fatalf("CleanTeam 返回错误: %v", err)
	}
	if !cleaned {
		t.Error("所有成员 SHUTDOWN 后 CleanTeam 应返回 true")
	}
}

// TestForceCleanTeam_不关闭成员 不 shutdown 直接强制删除
func TestForceCleanTeam_不关闭成员(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	tb.SpawnMember(ctx, "teammate1", "T1", nil, string(atschema.TeamRoleTeammate), "", "", "")

	// shutdownMembers=false → 直接删除
	success, err := tb.ForceCleanTeam(ctx, false)
	if err != nil {
		t.Fatalf("ForceCleanTeam 返回错误: %v", err)
	}
	if !success {
		t.Error("ForceCleanTeam(false) 应成功")
	}
}

// TestForceCleanTeam_关闭成员 shutdownMembers=true
func TestForceCleanTeam_关闭成员(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	tb.SpawnMember(ctx, "teammate1", "T1", nil, string(atschema.TeamRoleTeammate), "", "", "")

	// 将成员设为 ready 以便可以被 shutdown
	tb.db.Member().UpdateMemberStatus(ctx, "teammate1", tb.TeamName(), string(atschema.MemberStatusReady))

	success, err := tb.ForceCleanTeam(ctx, true)
	if err != nil {
		t.Fatalf("ForceCleanTeam 返回错误: %v", err)
	}
	if !success {
		t.Error("ForceCleanTeam(true) 应成功")
	}
}

// TestApprovePlan_空PlanID 空计划 ID 应返回失败
func TestApprovePlan_空PlanID(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	result := tb.ApprovePlan(ctx, "")
	if result.OK {
		t.Error("空 planID 应返回失败")
	}
}

// TestApprovePlan_不存在的PlanID 不存在的计划应返回失败
func TestApprovePlan_不存在的PlanID(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	result := tb.ApprovePlan(ctx, "nonexistent_plan_id")
	if result.OK {
		t.Error("不存在的 planID 应返回失败")
	}
}

// TestRefreshHumanAgentRoster_HITT未启用 HITT 未启用时不应 panic
func TestRefreshHumanAgentRoster_HITT未启用(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	// 不应 panic
	tb.RefreshHumanAgentRoster(ctx)
}

// TestRegisterCleanupPath_空路径 空路径应跳过
func TestRegisterCleanupPath_空路径(t *testing.T) {
	tb := newTestTeamBackend()
	tb.RegisterCleanupPath("")
	if len(tb.cleanupPaths) != 0 {
		t.Error("空路径不应注册到清理路径")
	}
}

// TestRegisterCleanupPath_有效路径 有效路径应注册
func TestRegisterCleanupPath_有效路径(t *testing.T) {
	tb := newTestTeamBackend()
	tb.RegisterCleanupPath("/tmp/test_cleanup")
	if len(tb.cleanupPaths) != 1 {
		t.Error("有效路径应注册到清理路径")
	}
}

// TestRemoveCleanupPaths_空列表 无清理路径时直接返回
func TestRemoveCleanupPaths_空列表(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()
	err := tb.RemoveCleanupPaths(ctx)
	if err != nil {
		t.Errorf("无清理路径时不应返回错误: %v", err)
	}
}

// TestRemoveCleanupPaths_不存在路径 路径不存在时跳过
func TestRemoveCleanupPaths_不存在路径(t *testing.T) {
	tb := newTestTeamBackend()
	tb.RegisterCleanupPath("/tmp/nonexistent_path_for_test_xxx")
	ctx := context.Background()
	err := tb.RemoveCleanupPaths(ctx)
	if err != nil {
		t.Errorf("不存在路径不应返回错误: %v", err)
	}
}

// TestShutdownMember_成员不存在 不存在的成员应返回失败
func TestShutdownMember_成员不存在(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	result := tb.ShutdownMember(ctx, "nonexistent_member")
	if result.OK {
		t.Error("不存在的成员应返回失败")
	}
}

// TestShutdownMember_已关闭 已 SHUTDOWN 的成员幂等返回成功
func TestShutdownMember_已关闭(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	tb.SpawnMember(ctx, "teammate1", "T1", nil, string(atschema.TeamRoleTeammate), "", "", "")
	tb.db.Member().UpdateMemberStatus(ctx, "teammate1", tb.TeamName(), string(atschema.MemberStatusShutdown))

	result := tb.ShutdownMember(ctx, "teammate1")
	if !result.OK {
		t.Errorf("已 SHUTDOWN 的成员应幂等返回成功: %s", result.Reason)
	}
}

// TestCancelMember_成员不存在 不存在的成员应返回失败
func TestCancelMember_成员不存在(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	result := tb.CancelMember(ctx, "nonexistent_member")
	if result.OK {
		t.Error("不存在的成员应返回失败")
	}
}

// TestSpawnMember_已存在成员 重复创建同名成员应返回失败
func TestSpawnMember_已存在成员(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	result := tb.SpawnMember(ctx, "teammate1", "T1", nil, string(atschema.TeamRoleTeammate), "", "", "")
	if !result.OK {
		t.Fatalf("首次 SpawnMember 应成功: %s", result.Reason)
	}
	// 再次创建同名成员应返回 false
	result2 := tb.SpawnMember(ctx, "teammate1", "T1", nil, string(atschema.TeamRoleTeammate), "", "", "")
	if result2.OK {
		t.Error("重复 SpawnMember 同名成员应返回失败")
	}
}

// TestStartupMember_回调失败 回调失败时应回滚状态
func TestStartupMember_回调失败2(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	tb.SpawnMember(ctx, "teammate1", "T1", nil, string(atschema.TeamRoleTeammate), "", "", "")

	// 回调返回错误
	started, err := tb.StartupMember(ctx, "teammate1", func(ctx context.Context, memberName string) error {
		return errors.New("spawn callback failed")
	})
	if err == nil {
		t.Error("回调失败时应返回错误")
	}
	if started {
		t.Error("回调失败时不应标记为已启动")
	}
}

// TestTeamBackend_GetTeamUpdatedAtState 测试团队 mtime 探针恒 present=true
//
// 偏差 D-1：Go 无 workspace_cache（md 文件 mtime 覆盖层），探针直读 DB 列，
// present 恒 true——行为等价上游「演化关闭」路径。
// Python: get_team_updated_at_state (team.py L1940-1969)
func TestTeamBackend_GetTeamUpdatedAtState(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()
	ts, present := tb.GetTeamUpdatedAtState(ctx)
	if !present {
		t.Fatal("present = false, want true（偏差 D-1）")
	}
	_ = ts
}

// TestTeamBackend_GetMemberUpdatedAtState 测试单成员 mtime 探针
//
// Python: get_member_updated_at_state (team.py L2007-2024)
func TestTeamBackend_GetMemberUpdatedAtState(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()

	// 成员行不存在：返回 (0, true)——没有「必须更新」信号
	ts, present := tb.GetMemberUpdatedAtState(ctx, "ghost", "prompt")
	if !present {
		t.Fatal("present = false, want true")
	}
	if ts != 0 {
		t.Fatalf("ts = %d, want 0（成员行不存在）", ts)
	}

	// 成员行存在：返回其 UpdatedAt
	_ = tb.db.Member().CreateMember(ctx, "alice", "test-team", "Alice", "{}", "ready", "teammate", "", "", "build_mode", "", "")
	ts2, present2 := tb.GetMemberUpdatedAtState(ctx, "alice", "prompt")
	if !present2 {
		t.Fatal("present = false, want true")
	}
	_ = ts2
}

// TestTeamBackend_ForkEnabled 测试 fork 开关读 spec 真值。
//
// Python: fork_enabled (team.py:505-517)——bool(spec.enable_fork)。
func TestTeamBackend_ForkEnabled(t *testing.T) {
	// 默认关闭（Python enable_fork: bool = False）
	tb := newTestTeamBackend()
	if tb.ForkEnabled() {
		t.Fatal("ForkEnabled() = true, want false（默认关闭）")
	}
	// WithForkEnabled(true) 后开放
	tb2 := newTestTeamBackendWithOptions(WithForkEnabled(true))
	if !tb2.ForkEnabled() {
		t.Fatal("ForkEnabled() = false, want true（WithForkEnabled(true)）")
	}
}

// TestTeamBackend_Stamp_空实现不panic 测试两个 stamp 空实现
//
// 偏差 D-1/D-4：present 恒 true，stamp 分支永不进入，故为空实现。
// Python: stamp_team_card_updated_at (L1971) / stamp_member_prompt_updated_at (L2025)
func TestTeamBackend_Stamp_空实现不panic(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()
	tb.StampTeamCardUpdatedAt(ctx, 123)
	tb.StampMemberPromptUpdatedAt(ctx, "leader", 123)
}

// TestBuildTeam_首次建队返回Outcome 验证新建路径的返回值。
func TestBuildTeam_首次建队返回Outcome(t *testing.T) {
	tb := newTestTeamBackend()
	outcome, err := tb.BuildTeam(context.Background(), "Test Team", "desc", "Leader", "leader desc", nil, nil)
	if err != nil {
		t.Fatalf("BuildTeam 返回错误: %v", err)
	}
	if outcome == nil {
		t.Fatal("outcome 不应为 nil")
	}
	if outcome.TakenOver {
		t.Fatal("首次建队 TakenOver 应为 false")
	}
}

// TestBuildTeam_二次调用接管 验证幂等接管路径（NEW_TEAM_IN_SESSION）。
//
// 新会话继承一个正在跑的团队时，承载协作政策的 build_team 结果随旧历史
// 一起消失，而团队/名册/任务都还在。因为那是政策的唯一交付点（F_76），
// 在这里失败会让 leader 只剩 bootstrap。
//
// Python: build_team Step 0 / _reattach_team (team.py L2164-2258)
func TestBuildTeam_二次调用接管(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()
	if _, err := tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil); err != nil {
		t.Fatalf("首次 BuildTeam 返回错误: %v", err)
	}
	outcome, err := tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	if err != nil {
		t.Fatalf("接管不应报错: %v", err)
	}
	if outcome == nil || !outcome.TakenOver {
		t.Fatalf("第二次调用 TakenOver 应为 true，实际 %+v", outcome)
	}
	// 接管不写行、不注册成员：leader 仍是唯一成员，且没有第二个成员被注册
	leader, err := tb.GetMember(ctx, "leader")
	if err != nil {
		t.Fatalf("GetMember 返回错误: %v", err)
	}
	if leader == nil {
		t.Fatal("接管后 leader 应仍在名册上")
	}
}

// TestBuildTeam_接管读回验证开关 验证能力参数不适用于接管，从行里读回。
// Python: _reattach_team —— self._enable_task_verification = bool(existing.enable_task_verification)
func TestBuildTeam_接管读回验证开关(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()
	if _, err := tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil); err != nil {
		t.Fatalf("首次 BuildTeam 返回错误: %v", err)
	}
	// 人工把行改成 true，模拟「团队建队时就配了验证闸」
	team, err := tb.DB().Team().GetTeam(ctx, tb.TeamName())
	if err != nil || team == nil {
		t.Fatalf("GetTeam 失败: %v", err)
	}
	team.EnableTaskVerification = true

	outcome, err := tb.BuildTeam(ctx, "Test Team", "desc", "Leader", "leader desc", nil, nil)
	if err != nil {
		t.Fatalf("接管返回错误: %v", err)
	}
	if !outcome.EnableTaskVerification {
		t.Fatal("接管应从团队行读回 enable_task_verification=true")
	}
}

// TestMemberMessagingAndSubtasksEnabled 验证两个探针。
// Python: member_messaging_enabled / member_subtasks_enabled (team.py L516-543)
func TestMemberMessagingAndSubtasksEnabled(t *testing.T) {
	tb := newTestTeamBackendWithOptions(
		WithMemberMessaging(true),
		WithMaxSubtaskDepth(2),
	)
	if !tb.MemberMessagingEnabled() {
		t.Fatal("MemberMessagingEnabled 应为 true")
	}
	if !tb.MemberSubtasksEnabled() {
		t.Fatal("MemberSubtasksEnabled 在 MaxSubtaskDepth>0 时应为 true")
	}
	tb0 := newTestTeamBackendWithOptions(WithMaxSubtaskDepth(0))
	if tb0.MemberSubtasksEnabled() {
		t.Fatal("MaxSubtaskDepth=0 时 MemberSubtasksEnabled 应为 false")
	}
}

// ──────────────────────────── AutostartUnstarted 测试 ────────────────────────────

// TestAutostartUnstarted_非Leader返回空 非 leader 不 spawn（它管不了）。
func TestAutostartUnstarted_非Leader返回空(t *testing.T) {
	called := false
	tb := NewTeamBackend("t", "m", false, database.NewInMemoryTeamDatabase(), newTestMessager(),
		WithOnMemberStarted(func(_ context.Context, _ string) error { called = true; return nil }))

	started, err := tb.AutostartUnstarted(context.Background(), false)
	require.NoError(t, err)
	assert.Nil(t, started)
	assert.False(t, called)
}

// TestAutostartUnstarted_回调nil返回空 没注入回调时不动作。
func TestAutostartUnstarted_回调nil返回空(t *testing.T) {
	tb := newTestTeamBackend()

	started, err := tb.AutostartUnstarted(context.Background(), false)
	require.NoError(t, err)
	assert.Nil(t, started)
}

// TestAutostartUnstarted_启动成员 回调注入后启动 UNSTARTED 成员。
func TestAutostartUnstarted_启动成员(t *testing.T) {
	var got []string
	tb := newTestTeamBackendWithOptions(
		WithOnMemberStarted(func(_ context.Context, name string) error {
			got = append(got, name)
			return nil
		}),
	)
	ctx := context.Background()
	tb.BuildTeam(ctx, "T", "d", "L", "ld", nil, nil)
	tb.SpawnMember(ctx, "a1", "A1", nil, string(atschema.TeamRoleTeammate), "", "", "")
	tb.SpawnMember(ctx, "a2", "A2", nil, string(atschema.TeamRoleTeammate), "", "", "")

	started, err := tb.AutostartUnstarted(ctx, false)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"a1", "a2"}, started)
	assert.ElementsMatch(t, []string{"a1", "a2"}, got)
}

// ──────────────────────────── Startup 的 task-scoped 筛选 ────────────────────────────

// setMemberLifetime 直接把 lifetime 写进成员 options（内存实现返回指针，改动即生效）。
func setMemberLifetime(t *testing.T, tb *TeamBackend, memberName string, lifetime database.MemberLifetime) {
	t.Helper()
	m, err := tb.db.Member().GetMember(context.Background(), memberName, tb.teamName)
	require.NoError(t, err)
	require.NotNil(t, m)
	m.Options = database.BuildMemberOptions(database.MemberOptionsInput{Lifetime: &lifetime})
}

// TestStartup_taskScoped无开放任务时跳过 默认不叫醒没有活儿的 task-scoped 成员。
func TestStartup_taskScoped无开放任务时跳过(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()
	tb.BuildTeam(ctx, "T", "d", "L", "ld", nil, nil)
	tb.SpawnMember(ctx, "resident", "R", nil, string(atschema.TeamRoleTeammate), "", "", "")
	tb.SpawnMember(ctx, "scoped", "S", nil, string(atschema.TeamRoleTeammate), "", "", "")
	setMemberLifetime(t, tb, "scoped", database.MemberLifetimeShutdown)

	started, err := tb.Startup(ctx, func(_ context.Context, _ string) error { return nil }, false)
	require.NoError(t, err)
	assert.Equal(t, []string{"resident"}, started, "task-scoped 且无开放任务的成员应跳过")
}

// TestStartup_includeIdleTaskScoped启动全部 广播路径要连空闲的 task-scoped 成员一起叫醒。
func TestStartup_includeIdleTaskScoped启动全部(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()
	tb.BuildTeam(ctx, "T", "d", "L", "ld", nil, nil)
	tb.SpawnMember(ctx, "resident", "R", nil, string(atschema.TeamRoleTeammate), "", "", "")
	tb.SpawnMember(ctx, "scoped", "S", nil, string(atschema.TeamRoleTeammate), "", "", "")
	setMemberLifetime(t, tb, "scoped", database.MemberLifetimeDormant)

	started, err := tb.Startup(ctx, func(_ context.Context, _ string) error { return nil }, true)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"resident", "scoped"}, started)
}

// TestStartup_taskScoped有开放任务时启动 板子上有活儿就必须起来。
func TestStartup_taskScoped有开放任务时启动(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()
	tb.BuildTeam(ctx, "T", "d", "L", "ld", nil, nil)
	tb.SpawnMember(ctx, "scoped", "S", nil, string(atschema.TeamRoleTeammate), "", "", "")
	setMemberLifetime(t, tb, "scoped", database.MemberLifetimeShutdown)

	// 给该成员挂一个非终态任务：先建任务再认领（认领即写入 assignee）
	assignee := "scoped"
	task, addErr := tb.taskManager.Add(ctx, "任务", "内容")
	require.NoError(t, addErr)
	ok, claimErr := tb.db.Task().ClaimTask(ctx, task.TaskID, assignee, fsm.TaskStatusInProgress)
	require.NoError(t, claimErr)
	require.True(t, ok)

	started, err := tb.Startup(ctx, func(_ context.Context, _ string) error { return nil }, false)
	require.NoError(t, err)
	assert.Equal(t, []string{"scoped"}, started, "有开放任务的 task-scoped 成员必须启动")
}

// closedMemberDB 让 Member() 返回一个会报错的 DAO，用于覆盖错误分支。
type closedMemberDB struct {
	database.TeamDatabase
}

// Member 返回永远报错的 DAO。
func (c closedMemberDB) Member() database.MemberDao { return errMemberDao{} }

// errMemberDao 所有查询都报错的 MemberDao 替身。
type errMemberDao struct {
	database.MemberDao
}

// GetMember 恒返回错误。
func (errMemberDao) GetMember(context.Context, string, string) (*database.TeamMember, error) {
	return nil, errors.New("boom")
}

// GetMemberStatus 恒返回错误语义（未找到）。
func (errMemberDao) GetMemberStatus(context.Context, string, string) (string, bool) {
	return "", false
}

// ──────────────────────────── ResolveLeaderMemberName / MemberExists 测试 ────────────────────────────

// TestResolveLeaderMemberName_构造期已知 构造时给了 leader 名就直接返回。
func TestResolveLeaderMemberName_构造期已知(t *testing.T) {
	tb := newTestTeamBackendWithOptions(WithLeaderMemberName("boss"))
	assert.Equal(t, "boss", tb.ResolveLeaderMemberName(context.Background()))
}

// TestResolveLeaderMemberName_从DB行解析 leader 名来自 team_info 行，并缓存。
func TestResolveLeaderMemberName_从DB行解析(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()
	tb.BuildTeam(ctx, "T", "d", "Leader", "ld", nil, nil)

	assert.Equal(t, "leader", tb.ResolveLeaderMemberName(ctx))
	// 第二次走缓存（字段已填）
	assert.Equal(t, "leader", tb.ResolveLeaderMemberName(ctx))
}

// TestResolveLeaderMemberName_团队行缺失返回空串 空团队返回空串而非报错。
//
// 用非 leader 的 backend：leader 在构造期就会把 memberName 回填成 leader 名，
// 只有普通成员才会真的去查 team_info 行。
func TestResolveLeaderMemberName_团队行缺失返回空串(t *testing.T) {
	tb := NewTeamBackend("test-team", "member", false,
		database.NewInMemoryTeamDatabase(), newTestMessager())
	assert.Equal(t, "", tb.ResolveLeaderMemberName(context.Background()))
}

// TestMemberExists 在册返回 true，不在返回 false。
func TestMemberExists(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()
	tb.BuildTeam(ctx, "T", "d", "Leader", "ld", nil, nil)
	tb.SpawnMember(ctx, "dev-1", "Dev", nil, string(atschema.TeamRoleTeammate), "", "", "")

	assert.True(t, tb.MemberExists(ctx, "dev-1"))
	assert.False(t, tb.MemberExists(ctx, "ghost"))
}

// TestGetMemberStatus 未知成员返回 false。
func TestGetMemberStatus(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()
	tb.BuildTeam(ctx, "T", "d", "Leader", "ld", nil, nil)
	tb.SpawnMember(ctx, "dev-1", "Dev", nil, string(atschema.TeamRoleTeammate), "", "", "")

	status, found := tb.GetMemberStatus(ctx, "dev-1")
	assert.True(t, found)
	assert.Equal(t, string(atschema.MemberStatusUnstarted), status)

	_, found = tb.GetMemberStatus(ctx, "ghost")
	assert.False(t, found)
}

// TestDeleteUnstartedMember_Backend 回滚未启动成员。
func TestDeleteUnstartedMember_Backend(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()
	tb.BuildTeam(ctx, "T", "d", "Leader", "ld", nil, nil)
	tb.SpawnMember(ctx, "dev-1", "Dev", nil, string(atschema.TeamRoleTeammate), "", "", "")

	assert.True(t, tb.DeleteUnstartedMember(ctx, "dev-1"))
	assert.False(t, tb.MemberExists(ctx, "dev-1"))
	assert.False(t, tb.DeleteUnstartedMember(ctx, "ghost"))
}

// TestSpawnMember_Lifetime与Isolation 新选项落到 options 里。
func TestSpawnMember_Lifetime与Isolation(t *testing.T) {
	tb := newTestTeamBackendWithOptions(WithWorktreeValidator(func(ctx context.Context, memberName string) error { return nil }))
	ctx := context.Background()
	tb.BuildTeam(ctx, "T", "d", "Leader", "ld", nil, nil)

	lifetime := database.MemberLifetimeDormant
	res := tb.SpawnMember(ctx, "dev-1", "Dev", nil, string(atschema.TeamRoleTeammate), "d", "", "",
		WithLifetime(&lifetime), WithIsolation("worktree"), WithPermissionsOverride(map[string]string{"bash": "deny"}))
	require.True(t, res.OK)

	member, err := tb.GetMember(ctx, "dev-1")
	require.NoError(t, err)
	require.NotNil(t, member)

	got := database.GetMemberLifetime(member)
	require.NotNil(t, got)
	assert.Equal(t, database.MemberLifetimeDormant, *got)

	wt := database.GetMemberWorktree(member)
	require.NotNil(t, wt)
	require.NotNil(t, wt.Isolation)
	assert.Equal(t, "worktree", *wt.Isolation)

	assert.Equal(t, map[string]string{"bash": "deny"}, database.GetMemberPermissionsOverride(member))
}

// TestSpawnMember_Isolation_无校验器报错 isolation=worktree 但未配置校验器 → fail。
// Python: tools/team.py:876-880（"no worktree validator was configured"）
func TestSpawnMember_Isolation_无校验器报错(t *testing.T) {
	tb := newTestTeamBackend()
	ctx := context.Background()
	tb.BuildTeam(ctx, "T", "d", "Leader", "ld", nil, nil)

	res := tb.SpawnMember(ctx, "dev-1", "Dev", nil, string(atschema.TeamRoleTeammate), "d", "", "",
		WithIsolation("worktree"))
	assert.False(t, res.OK)
	assert.Contains(t, res.Reason, "no worktree validator was configured")

	// 非法值 → fail（Python team.py:871-873）
	res2 := tb.SpawnMember(ctx, "dev-2", "Dev", nil, string(atschema.TeamRoleTeammate), "d", "", "",
		WithIsolation("chroot"))
	assert.False(t, res2.OK)
	assert.Contains(t, res2.Reason, "Invalid isolation")
}

// TestRegisterTeammate_边界 team 为 nil 时返回失败；prompt 为 nil 时不 panic。
func TestRegisterTeammate_边界(t *testing.T) {
	if res := RegisterTeammate(context.Background(), nil, RegisterTeammateInput{MemberName: "dev-1", DisplayName: "Dev", Desc: "d"}); res.OK {
		t.Fatal("team 为 nil 应失败")
	}

	tb := newTestTeamBackend()
	ctx := context.Background()
	tb.BuildTeam(ctx, "T", "d", "Leader", "ld", nil, nil)
	prompt := "干活"
	res := RegisterTeammate(ctx, tb, RegisterTeammateInput{MemberName: "dev-1", DisplayName: "Dev", Desc: "d", Prompt: prompt})
	require.True(t, res.OK)
	m, err := tb.GetMember(ctx, "dev-1")
	require.NoError(t, err)
	require.NotNil(t, m)
	assert.Equal(t, "干活", m.Prompt)
	assert.Equal(t, string(atschema.TeamRoleTeammate), m.Role, "RegisterTeammate 固定 teammate 角色")
}

// TestMemberExists_查询失败返回false 底层报错时安全返回 false。
func TestMemberExists_查询失败返回false(t *testing.T) {
	db := database.NewInMemoryTeamDatabase()
	tb := NewTeamBackend("t", "m", true, closedMemberDB{db}, newTestMessager())
	assert.False(t, tb.MemberExists(context.Background(), "x"))
}

// nilMemberDB Member() 返回 nil 的 TeamDatabase 替身。
type nilMemberDB struct {
	database.TeamDatabase
}

// Member 恒返回 nil。
func (nilMemberDB) Member() database.MemberDao { return nil }

// errTeamDB Team() 返回错误的 TeamDatabase 替身。
type errTeamDB struct {
	database.TeamDatabase
}

// Team 返回永远报错的 TeamDao。
func (errTeamDB) Team() database.TeamDao { return errTeamDao{} }

// errTeamDao 所有查询都报错的 TeamDao 替身。
type errTeamDao struct {
	database.TeamDao
}

// GetTeam 恒返回错误。
func (errTeamDao) GetTeam(context.Context, string) (*database.Team, error) {
	return nil, errors.New("boom")
}

// TestGetMemberStatus_成员DAO为nil 缺 Member() 时返回 false。
func TestGetMemberStatus_成员DAO为nil(t *testing.T) {
	tb := NewTeamBackend("t", "m", false, nilMemberDB{}, newTestMessager())
	_, found := tb.GetMemberStatus(context.Background(), "x")
	assert.False(t, found)
}

// TestResolveLeaderMemberName_读团队行报错 读失败返回空串且不 panic。
func TestResolveLeaderMemberName_读团队行报错(t *testing.T) {
	tb := NewTeamBackend("t", "m", false, errTeamDB{}, newTestMessager())
	assert.Equal(t, "", tb.ResolveLeaderMemberName(context.Background()))
}

// ──────────────────────────── 23.4c 模型组探针 ────────────────────────────

// tbGroupPoolBackend 构造带组池的 backend 测试件。
func tbGroupPoolBackend(t *testing.T) *TeamBackend {
	cfg := models.NewIntelliRouterConfig([]*models.IntelliRouterDeployment{
		{ModelName: "fast", APIKey: "k", APIBase: "b", Provider: "p", FallbackTag: "fast"},
		{ModelName: "smart", APIKey: "k", APIBase: "b", Provider: "p", FallbackTag: "smart"},
	})
	pool := cfg.ToPoolEntries()
	alloc, err := models.NewIntelliRouterAllocator(pool)
	if err != nil {
		t.Fatal(err)
	}
	return NewTeamBackend("t1", "leader", true, nil, nil,
		WithModelPoolProvider(func() []models.ModelPoolEntry { return pool }),
		WithModelAllocator(alloc),
	)
}

// TestTeamBackend_IsModelGroupPool 单条 "*"+intelli_router 才为真。
// Python: team.py:449-459 is_model_group_pool
func TestTeamBackend_IsModelGroupPool(t *testing.T) {
	tb := tbGroupPoolBackend(t)
	if !tb.IsModelGroupPool() {
		t.Fatal("组池应识别")
	}
	plain := NewTeamBackend("t1", "leader", true, nil, nil,
		WithModelPoolProvider(func() []models.ModelPoolEntry {
			return []models.ModelPoolEntry{*models.NewModelPoolEntry("m", "k", "b", "openai")}
		}))
	if plain.IsModelGroupPool() {
		t.Fatal("普通池不应识别")
	}
	if NewTeamBackend("t1", "leader", true, nil, nil).IsModelGroupPool() {
		t.Fatal("无池不应识别")
	}
}

// TestTeamBackend_ModelGroupLabel 委托 models.ModelGroupLabel。
// Python: team.py:461-465 model_group_label
func TestTeamBackend_ModelGroupLabel(t *testing.T) {
	tb := tbGroupPoolBackend(t)
	if tb.ModelGroupLabel() != models.INTELLI_ROUTER_UNIFIED_MODEL {
		t.Fatalf("label: %q", tb.ModelGroupLabel())
	}
	if NewTeamBackend("t1", "leader", true, nil, nil).ModelGroupLabel() != "" {
		t.Fatal("无池 label 空串")
	}
}

// TestTeamBackend_ListRouteTags 委托 allocator；非组池为空。
// Python: team.py:469-474 list_route_tags
func TestTeamBackend_ListRouteTags(t *testing.T) {
	tb := tbGroupPoolBackend(t)
	tags := tb.ListRouteTags()
	if len(tags) != 2 || tags[0] != "fast" || tags[1] != "smart" {
		t.Fatalf("tags: %v", tags)
	}
	if NewTeamBackend("t1", "leader", true, nil, nil).ListRouteTags() != nil {
		t.Fatal("无池 tags 空")
	}
}

// TestTeamBackend_MarkConsumeForkOnSpawn 验证 pending fork 的登记与一次性消费。
// Python: mark_fork_on_spawn / consume_fork_on_spawn (team.py:617-633)
func TestTeamBackend_MarkConsumeForkOnSpawn(t *testing.T) {
	tb := newTestTeamBackend()
	// 未登记 → nil
	if got := tb.ConsumeForkOnSpawn("mate"); got != nil {
		t.Fatal("未登记应返回 nil")
	}
	tb.MarkForkOnSpawn("mate", "code-ready", "leader", "before")
	info := tb.ConsumeForkOnSpawn("mate")
	if info == nil || info.Fork != "code-ready" || info.Source != "leader" || info.ForkMode != "before" {
		t.Fatalf("consume 结果不符: %+v", info)
	}
	// 一次性：再次消费为 nil
	if got := tb.ConsumeForkOnSpawn("mate"); got != nil {
		t.Fatal("fork 请求应被一次性消费")
	}
	// fork=true 形态
	tb.MarkForkOnSpawn("m2", true, "", "")
	info2 := tb.ConsumeForkOnSpawn("m2")
	if info2 == nil || info2.Fork != true || info2.Source != "" {
		t.Fatalf("fork=true 形态不符: %+v", info2)
	}
}

// TestTeamBackend_ForkState并发读写 验证 pendingForks 与本地 checkpoints
// 在 spawn 写入/成员回调消费、checkpoint 写/列并发下无数据竞争（-race 可见）。
// Python: team.py 单线程共享 _pending_forks/_local_checkpoints；Go 需加锁。
func TestTeamBackend_ForkState并发读写(t *testing.T) {
	tb := newTestTeamBackend()
	var wg sync.WaitGroup
	for idx := 0; idx < 8; idx++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			member := fmt.Sprintf("mate-%d", worker%2)
			for round := 0; round < 100; round++ {
				tb.MarkForkOnSpawn(member, "code-ready", "leader", "before")
				_ = tb.ConsumeForkOnSpawn(member)
				tb.StoreCheckpoint(fmt.Sprintf("cp-%d-%d", worker, round), round, "d", "leader")
				_ = tb.ListCheckpoints()
			}
		}(idx)
	}
	wg.Wait()
	got := tb.ListCheckpoints()
	if len(got) != 8*100 {
		t.Fatalf("ListCheckpoints len = %d, want %d", len(got), 8*100)
	}
}

// TestTeamBackend_Checkpoint回调锁外调用 验证注入回调在锁外调用——回调内
// 重入 ListCheckpoints 不会自锁。
func TestTeamBackend_Checkpoint回调锁外调用(t *testing.T) {
	tb := newTestTeamBackend()
	tb.SetStoreCheckpointFn(func(string, int, string, string) map[string]any {
		_ = tb.ListCheckpoints()
		return nil
	})
	done := make(chan struct{})
	go func() {
		tb.StoreCheckpoint("cp", 1, "", "leader")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("StoreCheckpoint 回调内重入 ListCheckpoints 死锁")
	}
}
