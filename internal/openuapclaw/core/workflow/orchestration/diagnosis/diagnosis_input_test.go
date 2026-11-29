package diagnosis

import (
	"strings"
	"testing"
)

// TestProblemInput_Validate_决策表 title/description TrimSpace 后非空。
func TestProblemInput_Validate_决策表(t *testing.T) {
	cases := []struct {
		name    string
		input   ProblemInput
		wantErr bool
	}{
		{"全字段合法", ProblemInput{Title: "推送收不到", Description: "高峰期必现", ProblemID: "T-1"}, false},
		{"title 空串缺失", ProblemInput{Title: "", Description: "x"}, true},
		{"title 纯空白缺失", ProblemInput{Title: "   ", Description: "x"}, true},
		{"description 空串缺失", ProblemInput{Title: "x", Description: ""}, true},
		{"description 纯空白缺失", ProblemInput{Title: "x", Description: " \t "}, true},
		{"可选字段全缺省合法", ProblemInput{Title: "x", Description: "y"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.input.Validate()
			if (err != nil) != c.wantErr {
				t.Fatalf("Validate() = %v, wantErr %v", err, c.wantErr)
			}
		})
	}
}

// TestProblemInput_Validate_错误信息 校验失败时错误信息含字段名。
func TestProblemInput_Validate_错误信息(t *testing.T) {
	missingTitle := ProblemInput{Description: "x"}
	if err := missingTitle.Validate(); err == nil {
		t.Fatal("title 缺失应返回错误")
	} else if !strings.Contains(err.Error(), "title") {
		t.Fatalf("错误信息应含字段名 title: %v", err)
	}
	missingDesc := ProblemInput{Title: "x"}
	if err := missingDesc.Validate(); err == nil {
		t.Fatal("description 缺失应返回错误")
	} else if !strings.Contains(err.Error(), "description") {
		t.Fatalf("错误信息应含字段名 description: %v", err)
	}
}
