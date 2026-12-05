package parser

import "testing"

func TestStripBanner(t *testing.T) {
	got := stripNoisePageLines([]string{
		"#   [cs.CL]  2 Aug 2023",
		"arXiv:1706.03762v7  [cs.CL]  2 Aug 2023",
		"# arXiv:1706.03762v7  [cs.CL]  2 Aug 2023",
		"Provided proper attribution is provided, Google hereby grants permission to",
	})
	for _, l := range got {
		if pdfArxivBannerRe.MatchString(l) || pdfArxivLineRe.MatchString(l) {
			t.Fatalf("横幅/arXiv 行未删: %q", l)
		}
	}
	if len(got) != 1 {
		t.Fatalf("仅应保留正文行: %v", got)
	}
}
