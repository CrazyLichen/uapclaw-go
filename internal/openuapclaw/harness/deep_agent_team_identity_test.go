package harness

import (
	"testing"
)

// TestDeepAgent_TeamIdentity默认nil 22.3 W3：单 agent 默认无团队身份。
func TestDeepAgent_TeamIdentity默认nil(t *testing.T) {
	d := newTestDeepAgent()
	if d.TeamIdentity() != nil {
		t.Fatal("默认 TeamIdentity 应为 nil（单 agent）")
	}
}

// TestDeepAgent_SetTeamIdentity读写 构造期注入面读写一致。
func TestDeepAgent_SetTeamIdentity读写(t *testing.T) {
	d := newTestDeepAgent()
	ti := &TeamIdentity{
		Role:         "leader",
		TeamName:     "t1",
		MemberName:   "m1",
		TurnProvider: func() (string, int) { return "turn-1", 3 },
	}
	d.SetTeamIdentity(ti)
	if d.TeamIdentity() != ti {
		t.Fatal("Set 后应返回同一实例")
	}
	id, num := d.TeamIdentity().TurnProvider()
	if id != "turn-1" || num != 3 {
		t.Fatalf("TurnProvider = (%q,%d), want (turn-1,3)", id, num)
	}
}
