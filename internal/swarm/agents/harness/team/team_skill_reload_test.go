package team

import (
	"context"
	"testing"
)

func TestReloadTeamSkillViewsAcrossManagers_空安全(t *testing.T) {
	ResetTeamManager("")
	if got, err := ReloadTeamSkillViewsAcrossManagers(context.Background(), ""); err != nil || got != 0 {
		t.Fatalf("got=%d", got)
	}
	mgr := GetTeamManager("test-channel")
	if got, err := mgr.ReloadTeamSkillViews(context.Background(), "sess-none"); err != nil || got != 0 {
		t.Fatalf("got=%d", got)
	}
	ResetTeamManager("test-channel")
}
