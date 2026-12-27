package team

import (
	"context"
	"testing"
)

func TestReloadTeamSkillViewsAcrossManagers_空安全(t *testing.T) {
	ResetTeamManager("")
	if got := ReloadTeamSkillViewsAcrossManagers(context.Background(), ""); got != 0 {
		t.Fatalf("got=%d", got)
	}
	mgr := GetTeamManager("test-channel")
	if got := mgr.ReloadTeamSkillViews(context.Background(), "sess-none"); got != 0 {
		t.Fatalf("got=%d", got)
	}
	ResetTeamManager("test-channel")
}
