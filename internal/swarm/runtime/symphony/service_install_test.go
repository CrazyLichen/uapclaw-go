package symphony

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
)

type codedTestError struct{ code string }

func (e codedTestError) Error() string     { return "err:" + e.code }
func (e codedTestError) ErrorCode() string { return e.code }

func TestInstallCandidate_InvalidRequestAndDisabled(t *testing.T) {
	svc := NewSwarmSymphonyService()
	got := svc.InstallCandidate(context.Background(), "bad", "recipe", 1, "", "", nil)
	if got["reason"] != "invalid_request_id" {
		t.Fatalf("got=%+v", got)
	}
	cfg := swarmcommon.DefaultSymphonyConfig()
	cfg.Enabled = false
	svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) { return cfg, nil }
	id := ExperienceRequestID("recipe", 1)
	got = svc.InstallCandidate(context.Background(), id, "recipe", 1, "", "", nil)
	if got["reason"] != "flow_disabled" {
		t.Fatalf("got=%+v", got)
	}
}

func TestInstallReceiptRoundTripAndErrors(t *testing.T) {
	root := t.TempDir()
	if readInstallReceipt(root, "req-1") != nil {
		t.Fatal("不存在回执应 nil")
	}
	receipt := map[string]any{
		"installed": true, "request_id": "req-1", "skill": map[string]any{"name": "p"},
	}
	if err := saveInstallReceipt(root, receipt); err != nil {
		t.Fatal(err)
	}
	loaded := readInstallReceipt(root, "req-1")
	if loaded == nil || loaded["installed"] != true {
		t.Fatalf("loaded=%+v", loaded)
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
	if err := saveInstallReceipt(root, map[string]any{"installed": true}); err == nil {
		t.Fatal("缺 request_id 应报错")
	}
}

func TestMapInstallErrorAndHelpers(t *testing.T) {
	if got := mapInstallError(codedTestError{code: "SKILL_INVALID_METADATA"}); got == nil || got["reason"] != "not_installable" {
		t.Fatalf("metadata err=%+v", got)
	}
	if got := mapInstallError(codedTestError{code: "SKILL_INVALID_PACKAGE"}); got == nil || got["reason"] != "not_installable" {
		t.Fatalf("package err=%+v", got)
	}
	if got := mapInstallError(codedTestError{code: "OTHER"}); got == nil || got["reason"] != "install_failed" {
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
	if got := copyReceiptMap(nil); got == nil || len(got) != 0 {
		t.Fatalf("copy nil=%v", got)
	}
	if got := installedSkill(map[string]any{"skill": "s"}); got != "s" {
		t.Fatalf("installedSkill=%v", got)
	}
}
