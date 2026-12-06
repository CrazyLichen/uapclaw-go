package runtime

// pending 检查点往返单测（恢复专项 v3）：save（CommitInterrupt→agentStorage
// Save 快照落 cp）→ 新 facade 同 sessionID（模拟重启后 SessionFor 重建）→
// load（PreRun→PreAgentExecute Recover 回灌）——pending 不丢。

import (
	"testing"

	gsession "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

func TestPendingCheckpointRoundTrip(t *testing.T) {
	r := &DiagnosisRunner{}
	sess1 := r.SessionFor("roundtrip-sess-1")
	p := &diagstate.DiagnosisPendingState{ComponentID: "confirm", InteractionType: "chat.ask_user_question"}
	r.saveDiagnosisPending(sess1, p)

	// 新 facade（模拟重启后 SessionFor 重建：同 sessionID 新实例）
	sess2 := gsession.NewSession(gsession.WithSessionID("roundtrip-sess-1"))
	got := r.loadDiagnosisPending(sess2)
	if got == nil {
		t.Fatal("重启后 pending 丢失（checkpoint 往返失败）")
	}
	if got.ComponentID != "confirm" {
		t.Fatalf("ComponentID 不符: %v", got.ComponentID)
	}
}
