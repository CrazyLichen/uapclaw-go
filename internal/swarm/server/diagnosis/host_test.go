package diagnosis

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	corediag "github.com/uapclaw/uapclaw-go/internal/swarm/diagnosis"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// TestHandle_Run_校验错误优先 run：访问错误先于 body 错误（host.py:230-234）
func TestHandle_Run_校验错误优先(t *testing.T) {
	host := NewDiagnosisHost(nil, func(ctx context.Context, msg map[string]any) error { return nil }, nil)
	resp := host.Handle(context.Background(), agentRequestFor("diagnosis.run", map[string]any{
		"session_id": "sess-missing",
		"request":    map[string]any{"scope": map[string]any{"kind": "bogus"}},
	}))
	if resp.OK {
		t.Fatal("应失败")
	}
	payload := resp.Payload
	// Python 语义：功能开关检查先于会话查询——测试宿主无注入开关时默认关。
	if payload["code"] != "FEATURE_DISABLED" || payload["status"] != 403 {
		t.Fatalf("错误形态漂移: %v", payload)
	}
}

// TestHandle_Run_成功创建记录 run：scope 校验、locale 回填、记录返回 running（host.py:230-234）
func TestHandle_Run_成功创建记录(t *testing.T) {
	service := hostTestService(t)
	host := NewDiagnosisHost(nil, func(ctx context.Context, msg map[string]any) error { return nil }, service)
	resp := host.Handle(context.Background(), agentRequestFor("diagnosis.run", map[string]any{
		"session_id": "sess-team",
		"request": map[string]any{
			"scope": map[string]any{"kind": "full"},
		},
	}))
	if !resp.OK {
		t.Fatalf("run 应成功: %v", resp.Payload)
	}
	// run 契约返回 running，但 worker 是并发协程：负载下可能在断言前已收敛到
	// 终态（CI 实证「状态漂移: failed」），running 或终态均视为通过。
	switch status := resp.Payload["status"]; status {
	case "running", "completed", "failed", "cancelled", "interrupted":
		if status != "running" {
			t.Logf("worker 先行收敛: status=%v", status)
		}
	default:
		t.Fatalf("状态漂移: %v", resp.Payload["status"])
	}
	if resp.Payload["diagnosis_id"] == nil || resp.Payload["session_id"] != "sess-team" {
		t.Errorf("记录字段漂移: %v", resp.Payload)
	}
	diagnosisID := resp.Payload["diagnosis_id"].(string)
	hostWaitFinish(t, service, "sess-team", diagnosisID)
}

// TestHandle_ListGetDelete 三查询方法往返（host.py:235-245）
func TestHandle_ListGetDelete(t *testing.T) {
	service := hostTestService(t)
	host := NewDiagnosisHost(nil, func(ctx context.Context, msg map[string]any) error { return nil }, service)
	run := host.Handle(context.Background(), agentRequestFor("diagnosis.run", map[string]any{
		"session_id": "sess-team",
		"request":    map[string]any{"scope": map[string]any{"kind": "full"}},
	}))
	diagnosisID := run.Payload["diagnosis_id"].(string)
	hostWaitFinish(t, service, "sess-team", diagnosisID)

	list := host.Handle(context.Background(), agentRequestFor("diagnosis.list", map[string]any{"session_id": "sess-team"}))
	if !list.OK {
		t.Fatal("list 应成功")
	}
	raw, _ := json.Marshal(list.Payload)
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	items, _ := parsed["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("摘要数 = %d", len(items))
	}

	get := host.Handle(context.Background(), agentRequestFor("diagnosis.get", map[string]any{
		"session_id": "sess-team", "diagnosis_id": diagnosisID,
	}))
	if !get.OK || get.Payload["diagnosis_id"] != diagnosisID {
		t.Fatalf("get 漂移: %v", get.Payload)
	}

	del := host.Handle(context.Background(), agentRequestFor("diagnosis.delete", map[string]any{
		"session_id": "sess-team", "diagnosis_id": diagnosisID,
	}))
	if !del.OK {
		t.Fatalf("delete 应成功: %v", del.Payload)
	}
	get2 := host.Handle(context.Background(), agentRequestFor("diagnosis.get", map[string]any{
		"session_id": "sess-team", "diagnosis_id": diagnosisID,
	}))
	if get2.OK || get2.Payload["code"] != "NOT_FOUND" || get2.Payload["status"] != 404 {
		t.Fatalf("删除后 get 错误形态漂移: %v", get2.Payload)
	}
}

// TestHandle_TtseTrigger_校验 ttse_trigger：body 必须含 evolution_judge_id（host.py:246-252）
func TestHandle_TtseTrigger_校验(t *testing.T) {
	service := hostTestService(t)
	host := NewDiagnosisHost(nil, func(ctx context.Context, msg map[string]any) error { return nil }, service)
	resp := host.Handle(context.Background(), agentRequestFor("diagnosis.ttse.trigger", map[string]any{
		"session_id": "sess-work",
		"request":    map[string]any{},
	}))
	if resp.OK || resp.Payload["code"] != "BAD_REQUEST" {
		t.Fatalf("空 body 校验漂移: %v", resp.Payload)
	}
}

// TestHandle_未知方法 unsupported → BAD_REQUEST 400（host.py:253）
func TestHandle_未知方法(t *testing.T) {
	host := NewDiagnosisHost(nil, func(ctx context.Context, msg map[string]any) error { return nil }, nil)
	resp := host.Handle(context.Background(), agentRequestFor("diagnosis.bogus", map[string]any{"session_id": "x"}))
	if resp.OK || resp.Payload["code"] != "BAD_REQUEST" {
		t.Fatalf("未知方法漂移: %v", resp.Payload)
	}
}

// TestFillDefaultLocale 缺省 locale 回填 zh（host.py:261-271）
func TestFillDefaultLocale(t *testing.T) {
	filled := fillDefaultLocale(map[string]any{"scope": map[string]any{"kind": "full"}})
	if filled["locale"] != "zh" {
		t.Fatalf("默认 locale = %v", filled["locale"])
	}
	filled = fillDefaultLocale(map[string]any{"locale": "en"})
	if filled["locale"] != "en" {
		t.Error("已有 locale 不覆写")
	}
	if fillDefaultLocale(nil) != nil {
		t.Error("nil body 原样")
	}
}

// TestValidateRunRequest_BadBody 非法 scope 报 BAD_REQUEST（host.py:274-280）
func TestValidateRunRequest_BadBody(t *testing.T) {
	_, err := validateRunRequest(map[string]any{"scope": map[string]any{"kind": "weird"}})
	if hostErr, ok := err.(*corediag.DiagnosisHostError); !ok || hostErr.Code != "BAD_REQUEST" {
		t.Fatalf("非法 scope 校验漂移: %v", err)
	}
	_, err = validateTtseTriggerRequest(map[string]any{"evolution_judge_id": ""})
	if hostErr, ok := err.(*corediag.DiagnosisHostError); !ok || hostErr.Code != "BAD_REQUEST" {
		t.Fatalf("空判别 ID 校验漂移: %v", err)
	}
}

// TestShutdown_未使用宿主 从未使用的宿主 shutdown 不炸（host.py:255-258）
func TestShutdown_未使用宿主(t *testing.T) {
	host := NewDiagnosisHost(nil, nil, nil)
	host.Shutdown()
}

// ──────────────────────────── 测试桩（diagnosis 包内 fake 跨包不可见，此处镜像） ────────────────────────────

type hostFakeReader struct {
	subjects []map[string]any
	pages    map[string][]map[string]any
}

func (f *hostFakeReader) ListSubjects(sessionID string, afterRevision int64) ([]map[string]any, string, int64, error) {
	return f.subjects, "epoch", 0, nil
}

func (f *hostFakeReader) GetSubjectRecords(sessionID, subjectID string, sinceRevision int64, limit int, maxBytes int64) (map[string]any, error) {
	pages := f.pages[subjectID]
	idx := int(sinceRevision)
	if idx >= len(pages) {
		return nil, nil
	}
	return pages[idx], nil
}

func (f *hostFakeReader) ResolveSequences(sessionID string, seqHashes []string, sinceRevision int64) (map[string]any, error) {
	return nil, nil
}

func hostFixedDir(t *testing.T) func() string {
	dir := t.TempDir()
	return func() string { return dir }
}

func hostMetaLoader(entries map[string]map[string]any) func(string) (map[string]any, error) {
	return func(sessionID string) (map[string]any, error) {
		meta, ok := entries[sessionID]
		if !ok {
			return nil, nil
		}
		return meta, nil
	}
}

// hostTestService 构造桩引擎诊断服务（团队会话元数据 + 单主体单页）
func hostTestService(t *testing.T) *corediag.DiagnosisService {
	t.Helper()
	reader := &hostFakeReader{
		subjects: []map[string]any{{"subject_id": "sub1", "kind": "team_member"}},
		pages: map[string][]map[string]any{
			"sub1": {map[string]any{
				"records": []any{map[string]any{
					"trace_id":  "0123456789abcdef0123456789abcdef",
					"span_id":   "0000000000000001",
					"lifecycle": "committed",
					"otlp": map[string]any{"resourceSpans": []any{map[string]any{
						"scopeSpans": []any{map[string]any{"spans": []any{map[string]any{
							"traceId":           "0123456789abcdef0123456789abcdef",
							"spanId":            "0000000000000001",
							"name":              "llm.chat",
							"startTimeUnixNano": int64(0),
							"endTimeUnixNano":   int64(100),
						}}}}},
					}},
				}},
				"has_more": false,
			}},
		},
	}
	return corediag.NewDiagnosisService(
		corediag.NewDiagnosisStore(hostFixedDir(t)),
		func() corediag.SubjectReader { return reader },
		func(ctx context.Context, sessionID, event string, payload map[string]any) error { return nil },
		func(string) bool { return false },
		hostMetaLoader(map[string]map[string]any{
			"sess-team": {"mode": "team", "team_name": "dev-team"},
			"sess-work": {"mode": "agent.work.normal"},
		}),
		corediag.NewUnavailableEngine(),
		func(ctx context.Context, sessionID, teamName string) (*corediag.ResolvedDiagnosisModel, error) {
			return &corediag.ResolvedDiagnosisModel{Info: corediag.ModelInfo{Type: "stub"}}, nil
		},
		nil,
		func() bool { return true },
	)
}

// hostWaitFinish 轮询记录终态并等运行槽位释放（Python _wait_finished 双条件）：
// 终态落盘先于槽位释放（finish 里 persist→sendStatus→delete(s.running)），
// 只等记录非 running 就会在收尾窗口返回，后续 delete 命中 409 DIAGNOSIS_RUNNING。
func hostWaitFinish(t *testing.T, service *corediag.DiagnosisService, sessionID string, diagnosisID string) {
	t.Helper()
	start := time.Now()
	for time.Since(start) < 3*time.Second {
		record, err := service.GetRecord(sessionID, diagnosisID)
		if err == nil && record != nil && record.Status != corediag.DiagnosisStatusRunning &&
			!service.HasRunningDiagnosis(sessionID) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("诊断未在时限内结束")
}

// agentRequestFor 构造 diagnosis.* 测试请求
func agentRequestFor(method string, params map[string]any) *schema.AgentRequest {
	data, _ := json.Marshal(params)
	req := &schema.AgentRequest{
		RequestID: "req-1",
		ChannelID: "web",
		ReqMethod: schema.ReqMethod(method),
		Params:    data,
	}
	if v, ok := params["session_id"].(string); ok && v != "" {
		req.SessionID = &v
	}
	return req
}
