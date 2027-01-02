package symphony

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
)

type codedTestError struct{ code string }

func (e codedTestError) Error() string     { return "err:" + e.code }
func (e codedTestError) ErrorCode() string { return e.code }

func TestInstallCandidate_InvalidRequestAndDisabled(t *testing.T) {
	svc := NewSwarmSymphonyService()
	got := svc.InstallCandidate(context.Background(), "bad", "recipe", 1, "", "", nil)
	if got.Reason != "invalid_request_id" {
		t.Fatalf("got=%+v", got)
	}
	cfg := swarmcommon.DefaultSymphonyConfig()
	cfg.Enabled = false
	svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) { return cfg, nil }
	id := ExperienceRequestID("recipe", 1)
	got = svc.InstallCandidate(context.Background(), id, "recipe", 1, "", "", nil)
	if got.Reason != "flow_disabled" {
		t.Fatalf("got=%+v", got)
	}
}

func TestInstallReceiptRoundTripAndErrors(t *testing.T) {
	root := t.TempDir()
	if readInstallReceipt(root, "req-1") != nil {
		t.Fatal("不存在回执应 nil")
	}
	version := "1.0.0"
	receipt := InstallReceipt{
		Installed: true, NewlyInstalled: true, RequestID: "req-1",
		RecipeID: "recipe-1", RecipeVersion: 1, PackageID: "pkg-1", Integrity: "sha",
		Skill: &InstalledSkill{Name: "p", Version: &version},
	}
	if err := saveInstallReceipt(root, receipt); err != nil {
		t.Fatal(err)
	}
	loaded := readInstallReceipt(root, "req-1")
	if loaded == nil || !loaded.Installed || loaded.RequestID != "req-1" || loaded.Skill == nil || loaded.Skill.Name != "p" {
		t.Fatalf("loaded=%+v", loaded)
	}
	if loaded.Skill.Version == nil || *loaded.Skill.Version != "1.0.0" {
		t.Fatalf("loaded skill=%+v", loaded.Skill)
	}
	if readInstallReceipt(root, "req-2") != nil {
		t.Fatal("不同 request_id 应 nil")
	}
	// 损坏/不匹配/installed 非 bool
	path := filepath.Join(root, "install_receipts", "bad.json")
	if err := os.WriteFile(path, []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	if readInstallReceipt(root, "bad") != nil {
		t.Fatal("坏 JSON 应 nil")
	}
	if err := os.WriteFile(path, []byte(`{"request_id":"other","installed":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if readInstallReceipt(root, "bad") != nil {
		t.Fatal("request_id 不匹配应 nil")
	}
	if err := os.WriteFile(path, []byte(`{"request_id":"bad","installed":"yes"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if readInstallReceipt(root, "bad") != nil {
		t.Fatal("installed 非 bool 应 nil")
	}
	if err := saveInstallReceipt(root, InstallReceipt{Installed: true}); err == nil {
		t.Fatal("缺 request_id 应报错")
	}
}

func TestMapInstallErrorAndHelpers(t *testing.T) {
	if got := mapInstallError(codedTestError{code: "SKILL_INVALID_METADATA"}); got == nil || got.Reason != "not_installable" || len(got.Details) != 1 {
		t.Fatalf("metadata err=%+v", got)
	}
	if got := mapInstallError(codedTestError{code: "SKILL_INVALID_PACKAGE"}); got == nil || got.Reason != "not_installable" {
		t.Fatalf("package err=%+v", got)
	}
	if got := mapInstallError(codedTestError{code: "OTHER"}); got == nil || got.Reason != "install_failed" {
		t.Fatalf("other err=%+v", got)
	}
	if got := mapInstallError(os.ErrNotExist); got != nil {
		t.Fatalf("plain err=%+v", got)
	}
	if got := mapStringValue(map[string]any{"a": "b"}, "a"); got != "b" {
		t.Fatalf("got=%q", got)
	}
	if got := mapStringValue(map[string]any{"a": 1}, "a"); got != "" {
		t.Fatalf("got=%q", got)
	}
	if got := installedSkillFromMap(map[string]any{"skill": map[string]any{"name": "p", "version": "1.0"}}); got == nil || got.Name != "p" || got.Version == nil {
		t.Fatalf("installedSkillFromMap=%+v", got)
	}
	if got := installedSkillFromMap(map[string]any{"skill": "s"}); got != nil {
		t.Fatalf("非对象 skill 应为 nil: %+v", got)
	}
	if got := installedSkillFromMap(nil); got != nil {
		t.Fatalf("nil installed 应为 nil: %+v", got)
	}
}

// TestInstallResultAndReceiptJSONCompatibility 验证结构体 JSON 与既有 Python dict 形状兼容。
func TestInstallResultAndReceiptJSONCompatibility(t *testing.T) {
	trueVal := true
	falseVal := false
	replayReceipt := InstallReceipt{
		Installed: true, NewlyInstalled: false, Replayed: true,
		RecipeID: "recipe-1", RecipeVersion: 1, PackageID: "pkg-1", Integrity: "sha-1", RequestID: "req-1",
		Skill: &InstalledSkill{Name: "pack", Description: "d", Version: nil, SkillType: "skillpack", Source: "local", WorkspacePath: "/w"},
	}
	cases := []struct {
		name   string
		result InstallCandidateResult
		want   string
	}{
		{
			name:   "invalid_request_id",
			result: InstallCandidateResult{Installed: false, Reason: "invalid_request_id"},
			want:   `{"installed":false,"reason":"invalid_request_id"}`,
		},
		{
			name: "rejected",
			result: InstallCandidateResult{
				Installed: false, NewlyInstalled: &falseVal, Replayed: &falseVal,
				Reason: "rejected", Details: []string{}, RecipeID: "recipe-1", RecipeVersion: 1, RequestID: "req-1",
			},
			want: `{"installed":false,"newly_installed":false,"replayed":false,"reason":"rejected","details":[],"recipe_id":"recipe-1","recipe_version":1,"request_id":"req-1"}`,
		},
		{
			name: "success",
			result: InstallCandidateResult{
				Installed: true, NewlyInstalled: &trueVal, Replayed: &falseVal,
				RecipeID: "recipe-1", RecipeVersion: 1, PackageID: "pkg-1", Integrity: "sha-1", RequestID: "req-1",
				Skill: &InstalledSkill{Name: "pack", Description: "d", Version: nil, SkillType: "skillpack", Source: "local", WorkspacePath: "/w"},
			},
			want: `{"installed":true,"newly_installed":true,"replayed":false,"recipe_id":"recipe-1","recipe_version":1,"package_id":"pkg-1","integrity":"sha-1","request_id":"req-1","skill":{"name":"pack","description":"d","version":null,"skill_type":"skillpack","source":"local","workspace_path":"/w"}}`,
		},
		{
			name:   "replayed",
			result: replayReceipt.toResult(),
			want:   `{"installed":true,"newly_installed":false,"replayed":true,"recipe_id":"recipe-1","recipe_version":1,"package_id":"pkg-1","integrity":"sha-1","request_id":"req-1","skill":{"name":"pack","description":"d","version":null,"skill_type":"skillpack","source":"local","workspace_path":"/w"}}`,
		},
		{
			name:   "install_failed",
			result: InstallCandidateResult{Installed: false, Reason: "install_failed"},
			want:   `{"installed":false,"reason":"install_failed"}`,
		},
	}
	for _, tc := range cases {
		data, err := json.Marshal(tc.result)
		if err != nil {
			t.Fatalf("%s marshal: %v", tc.name, err)
		}
		var got, want any
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatalf("%s got decode: %v", tc.name, err)
		}
		if err := json.Unmarshal([]byte(tc.want), &want); err != nil {
			t.Fatalf("%s want decode: %v", tc.name, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s JSON mismatch:\n got=%s\nwant=%s", tc.name, data, tc.want)
		}
	}
	// 回执落盘 JSON 键形状与旧 map 一致
	root := t.TempDir()
	version := "1.0.0"
	receipt := InstallReceipt{
		Installed: true, NewlyInstalled: true, Replayed: false,
		RecipeID: "recipe-1", RecipeVersion: 1, PackageID: "pkg-1", Integrity: "sha-1", RequestID: "req-1",
		Skill: &InstalledSkill{Name: "pack", Description: "d", Version: &version, SkillType: "skillpack", Source: "local", WorkspacePath: "/w"},
	}
	if err := saveInstallReceipt(root, receipt); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "install_receipts", "req-1.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"installed":true,"newly_installed":true,"replayed":false,"recipe_id":"recipe-1","recipe_version":1,"package_id":"pkg-1","integrity":"sha-1","request_id":"req-1","skill":{"name":"pack","description":"d","version":"1.0.0","skill_type":"skillpack","source":"local","workspace_path":"/w"}}`
	var gotMap, wantMap any
	if err := json.Unmarshal(data, &gotMap); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &wantMap); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotMap, wantMap) {
		t.Fatalf("receipt JSON mismatch:\n got=%s\nwant=%s", data, want)
	}
}
