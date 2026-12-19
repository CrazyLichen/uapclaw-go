package observability

import "testing"

// TestNextExecutionSubjectRequestNumber_递增 同会话同主体单调递增。
// Python: span_context.py:555-564
func TestNextExecutionSubjectRequestNumber_递增(t *testing.T) {
	ResetTrajectoryContextState()
	if got := NextExecutionSubjectRequestNumber("s1", "m1"); got != 1 {
		t.Fatalf("首个序号应为 1，实际 %d", got)
	}
	if got := NextExecutionSubjectRequestNumber("s1", "m1"); got != 2 {
		t.Fatalf("序号应递增，实际 %d", got)
	}
	if got := NextExecutionSubjectRequestNumber("s1", "m2"); got != 1 {
		t.Fatalf("不同主体独立计数，实际 %d", got)
	}
}

// TestContextWindow_读回与推进 窗口读回、基线判定、delta 生成。
// Python: span_context.py:606-699
func TestContextWindow_读回与推进(t *testing.T) {
	ResetTrajectoryContextState()
	if CurrentContextWindowMessages("s1", "m1") != nil {
		t.Fatal("未提交窗口应返回 nil")
	}
	msgs := []map[string]any{
		{"message_id": "a", "role": "user", "content": "hi"},
		{"message_id": "b", "role": "assistant", "content": "yo"},
	}
	_, seq1, base1, delta1, baseline := AdvanceContextWindow("s1", "m1", "w1", msgs)
	if !baseline || seq1 != 1 || base1 != "" || len(delta1) != 0 {
		t.Fatalf("首窗应为纪元基线 seq=1 无 delta: baseline=%v seq=%d base=%q delta=%v", baseline, seq1, base1, delta1)
	}
	got := CurrentContextWindowMessages("s1", "m1")
	if got == nil || got[0]["message_id"] != "a" || len(got) != 2 {
		t.Fatalf("窗口读回不符: %v", got)
	}
	msgs2 := []map[string]any{
		{"message_id": "b", "role": "assistant", "content": "yo"},
		{"message_id": "c", "role": "user", "content": "next"},
	}
	_, seq2, base2, delta2, _ := AdvanceContextWindow("s1", "m1", "w2", msgs2)
	if seq2 != 2 || base2 != "w1" {
		t.Fatalf("序号与基窗不符: seq=%d base=%q", seq2, base2)
	}
	if len(delta2) != 3 {
		t.Fatalf("应为 remove+move+insert 三条（b 换位 1→0 触发 move，对齐 Python），实际 %v", delta2)
	}
	if delta2[0]["op"] != "remove" || delta2[1]["op"] != "move" || delta2[2]["op"] != "insert" {
		t.Fatalf("delta 顺序漂移: %v", delta2)
	}
}

// TestNextTrajectorySubjectPosition_共享序号 同键共享序号域。
// Python: span_context.py:702-713
func TestNextTrajectorySubjectPosition_共享序号(t *testing.T) {
	ResetTrajectoryContextState()
	_, s1 := NextTrajectorySubjectPosition("s9", "m1")
	_, s2 := NextTrajectorySubjectPosition("s9", "m1")
	if s2 != s1+1 {
		t.Fatalf("共享序号应递增: %d -> %d", s1, s2)
	}
}

// TestAdvanceContextWindow_操作顺序与组合 delta 顺序对齐 Python：先扫 before 产
// remove，再按 current 顺序产 insert/move/replace（span_context.py:629-699）。
func TestAdvanceContextWindow_操作顺序与组合(t *testing.T) {
	ResetTrajectoryContextState()
	msgs := []map[string]any{
		{"message_id": "a", "role": "user", "content": "hi"},
		{"message_id": "b", "role": "assistant", "content": "yo"},
		{"message_id": "c", "role": "user", "content": "q"},
	}
	AdvanceContextWindow("s1", "m1", "w1", msgs)
	// a 同位内容变（replace）、c 移除（remove）、d 新增（insert）、b 不变
	msgs2 := []map[string]any{
		{"message_id": "a", "role": "user", "content": "hi~"},
		{"message_id": "b", "role": "assistant", "content": "yo"},
		{"message_id": "d", "role": "user", "content": "n"},
	}
	_, _, _, delta, _ := AdvanceContextWindow("s1", "m1", "w2", msgs2)
	ops := make([]string, 0, len(delta))
	for _, d := range delta {
		ops = append(ops, d["op"].(string))
	}
	want := []string{"remove", "replace", "insert"}
	if len(ops) != len(want) {
		t.Fatalf("操作数应为 %d，实际 %v（%v）", len(want), ops, delta)
	}
	for i := range want {
		if ops[i] != want[i] {
			t.Fatalf("delta 顺序漂移：want %v got %v", want, ops)
		}
	}
}

// TestAdvanceContextWindow_换位触发move 同 id 换位产生 move（from_index→index）。
func TestAdvanceContextWindow_换位触发move(t *testing.T) {
	ResetTrajectoryContextState()
	msgs := []map[string]any{
		{"message_id": "a", "role": "user", "content": "hi"},
		{"message_id": "b", "role": "assistant", "content": "yo"},
	}
	AdvanceContextWindow("s1", "m1", "w1", msgs)
	msgs2 := []map[string]any{
		{"message_id": "b", "role": "assistant", "content": "yo"},
		{"message_id": "a", "role": "user", "content": "hi"},
	}
	_, _, _, delta, _ := AdvanceContextWindow("s1", "m1", "w2", msgs2)
	var move map[string]any
	for _, d := range delta {
		if d["op"] == "move" {
			move = d
		}
	}
	if move == nil {
		t.Fatalf("同 id 换位应产生 move，实际 %v", delta)
	}
	// current 顺序：b 先（1→0），a 后（0→1）；最后一条 move 即 a 的
	if move["from_index"] != 0 || move["index"] != 1 || move["message_id"] != "a" {
		t.Fatalf("move 字段不符: %v", move)
	}
}

// TestAdvanceContextWindow_同位内容变触发replace 同 id 同位但指纹变产生 replace。
func TestAdvanceContextWindow_同位内容变触发replace(t *testing.T) {
	ResetTrajectoryContextState()
	msgs := []map[string]any{
		{"message_id": "a", "role": "user", "content": "hi"},
	}
	AdvanceContextWindow("s1", "m1", "w1", msgs)
	msgs2 := []map[string]any{
		{"message_id": "a", "role": "user", "content": "hi~"},
	}
	_, _, _, delta, _ := AdvanceContextWindow("s1", "m1", "w2", msgs2)
	if len(delta) != 1 || delta[0]["op"] != "replace" {
		t.Fatalf("应为单条 replace，实际 %v", delta)
	}
	if delta[0]["message_id"] != "a" || delta[0]["index"] != 0 {
		t.Fatalf("replace 字段不符: %v", delta[0])
	}
}
