package adapter

import (
	"context"
	"encoding/json"
	"testing"

	swarmtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	swarmsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

func TestHandleUserAnswer_SymphonyExperienceRejectClientPath(t *testing.T) {
	d := NewDeepAdapter()
	d.MarkAsSessionScoped("s1")
	raw, _ := json.Marshal(map[string]any{
		"request_id":    "symphony_experience_x",
		"answers":       []any{map[string]any{"selected_options": []any{"暂不创建"}}},
		"artifact_path": "/tmp/evil",
	})
	req := schema.NewAgentRequest("r1", "c1", schema.ReqMethod("chat.user_answer"), raw)
	resp, err := d.HandleUserAnswer(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Payload["accepted"] != false || resp.Payload["reason"] != "client_path_rejected" {
		t.Fatalf("payload=%+v", resp.Payload)
	}
}

func TestHandleUserAnswer_SymphonyExperienceDeferAndInvalidRecipe(t *testing.T) {
	prev := swarmtools.GetSwarmSymphonyService()
	svc := swarmsymphony.NewSwarmSymphonyService()
	swarmtools.SetSwarmSymphonyService(svc)
	t.Cleanup(func() { swarmtools.SetSwarmSymphonyService(prev) })
	d := NewDeepAdapter()
	d.MarkAsSessionScoped("s1")
	raw, _ := json.Marshal(map[string]any{
		"request_id":     "symphony_experience_x",
		"recipe_id":      "recipe-1",
		"recipe_version": 1,
		"answers":        []any{map[string]any{"selected_options": []any{"暂不创建"}}},
	})
	req := schema.NewAgentRequest("r1", "c1", schema.ReqMethod("chat.user_answer"), raw)
	resp, err := d.HandleUserAnswer(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Payload["accepted"] != true || resp.Payload["resolved"] != true || resp.Payload["deferred"] != true || resp.Payload["installed"] != false {
		t.Fatalf("payload=%+v", resp.Payload)
	}
	if resp.Payload["recipe_id"] != "recipe-1" || resp.Payload["recipe_version"] != 1 {
		t.Fatalf("recipe payload=%+v", resp.Payload)
	}
	badRaw, _ := json.Marshal(map[string]any{
		"request_id":     "symphony_experience_x",
		"recipe_id":      "recipe-1",
		"recipe_version": 0,
		"answers":        []any{map[string]any{"selected_options": []any{"install"}}},
	})
	badReq := schema.NewAgentRequest("r2", "c1", schema.ReqMethod("chat.user_answer"), badRaw)
	badResp, err := d.HandleUserAnswer(context.Background(), badReq)
	if err != nil {
		t.Fatal(err)
	}
	if badResp.Payload["accepted"] != false || badResp.Payload["resolved"] != false {
		t.Fatalf("bad payload=%+v", badResp.Payload)
	}
}

func TestSymphonyAnswerHelpers(t *testing.T) {
	if got := evolutionMetaFromParams(map[string]any{"_evolution_meta": map[string]any{"a": 1}}); got["a"] != 1 {
		t.Fatalf("meta=%+v", got)
	}
	if got := evolutionMetaFromParams(nil); len(got) != 0 {
		t.Fatalf("nil meta=%+v", got)
	}
	if !containsClientArtifactField(map[string]any{"output": map[string]any{"output_path": "/x"}}) {
		t.Fatal("嵌套 output_path 应命中")
	}
	if !containsClientArtifactField(map[string]any{"package_path": "/x"}) {
		t.Fatal("顶级 package_path 应命中")
	}
	if containsClientArtifactField(map[string]any{"project_dir": "/x", "cwd": "/x"}) {
		t.Fatal("transport context 应放行")
	}
	if containsClientArtifactField(map[string]any{"arr": []any{map[string]any{"target_dir": "/x"}}}) == false {
		t.Fatal("列表内字段应命中")
	}
	if !answersSelectOption([]ApprovalAnswer{{SelectedOptions: []string{"  INSTALL "}}}, []string{"安装", "install"}) {
		t.Fatal("大小写/空白应匹配")
	}
	if answersSelectOption([]ApprovalAnswer{{SelectedOptions: []string{"defer"}}}, []string{"安装", "install"}) {
		t.Fatal("defer 不应匹配 install")
	}
	if got := toStringSymphony(nil); got != "" {
		t.Fatalf("nil str=%q", got)
	}
	if got := toStringSymphony(12); got != "12" {
		t.Fatalf("num str=%q", got)
	}
	// nil params 拒绝
	d := NewDeepAdapter()
	payload := d.handleSymphonyExperienceAnswer(context.Background(), "symphony_experience_x", nil, nil)
	if payload["accepted"] != false || payload["reason"] != "client_path_rejected" {
		t.Fatalf("nil params payload=%+v", payload)
	}
}
