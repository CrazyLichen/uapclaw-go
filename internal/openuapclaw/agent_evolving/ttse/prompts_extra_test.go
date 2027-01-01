package ttse

import (
	"strings"
	"testing"
)

func TestPrompts_TipAndInvalidHintBranches(t *testing.T) {
	tipMerge := DreamMergePrompt("tip", "0. count=1 | r", "(none)", "bash,code")
	if !strings.Contains(tipMerge, "TIP constraints") || !strings.Contains(tipMerge, "Available Capabilities") {
		t.Fatalf("tip merge prompt=%s", tipMerge)
	}
	factMerge := DreamMergePrompt("fact", "0. count=1 | r", "", "")
	if !strings.Contains(factMerge, "FACT constraints") || !strings.Contains(factMerge, "(none)") {
		t.Fatalf("fact merge prompt=%s", factMerge)
	}
	tipConst := dreamTipOrFactMergeConstraints("tip", "")
	if !strings.Contains(tipConst, "TIP constraints") || !strings.Contains(tipConst, "(none)") {
		t.Fatalf("tipConst=%s", tipConst)
	}
	tipConst2 := dreamTipOrFactMergeConstraints("tip", "bash")
	if !strings.Contains(tipConst2, "Available Capabilities:\nbash") {
		t.Fatalf("tipConst2=%s", tipConst2)
	}
	if got := dreamTipOrFactMergeConstraints("fact", "bash"); !strings.Contains(got, "FACT constraints") {
		t.Fatalf("factConst=%s", got)
	}
	tipCluster := DreamClusterPrompt("tip", "cat", "0. count=1 | r", 2, "")
	if !strings.Contains(tipCluster, "TIP note") {
		t.Fatalf("tipCluster=%s", tipCluster)
	}
	factCluster := DreamClusterPrompt("", "cat", "0. count=1 | r", 2, "- id=c1 | description=d")
	if !strings.Contains(factCluster, "FACT note") || !strings.Contains(factCluster, "ATTACH") {
		t.Fatalf("factCluster=%s", factCluster)
	}
	retryMerge := DreamCategoryMergePrompt("tip", "cat", "0. r", "0: 0,1", "bash", true)
	if !strings.Contains(retryMerge, "Previous CANONICAL was invalid") || !strings.Contains(retryMerge, "TIP constraints") {
		t.Fatalf("retryMerge=%s", retryMerge)
	}
	emptyTrack := DreamCategoryMergePrompt("", "cat", "0. r", "0: 0,1", "", false)
	if !strings.Contains(emptyTrack, "FACT rules") {
		t.Fatalf("emptyTrack=%s", emptyTrack)
	}
}
