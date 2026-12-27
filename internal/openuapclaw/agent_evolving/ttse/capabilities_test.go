package ttse

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type fakeCapabilitySource struct {
	skills    []CapabilityInfo
	tools     []CapabilityInfo
	skillsErr error
	toolsErr  error
}

func (f *fakeCapabilitySource) ToolInfos(context.Context) ([]CapabilityInfo, error) {
	return f.tools, f.toolsErr
}
func (f *fakeCapabilitySource) Skills(context.Context) ([]CapabilityInfo, error) {
	return f.skills, f.skillsErr
}

func TestRenderCapabilities_正常与截断(t *testing.T) {
	longDesc := strings.Repeat("描", 140)
	src := &fakeCapabilitySource{
		skills: []CapabilityInfo{{Name: "chart", Description: longDesc}, {Name: " ", Description: "skip"}},
		tools:  []CapabilityInfo{{Name: "python_exec", Description: "run python"}},
	}
	got := RenderCapabilities(context.Background(), src)
	if !strings.HasPrefix(got, "BUILT-IN SKILLS (load a skill's SKILL.md with the read tool when its description matches your task):\n- skill `chart`: ") {
		t.Errorf("技能头不符: %s", got)
	}
	if strings.Contains(got, "skill ` `") {
		t.Errorf("空技能名应跳过")
	}
	if !strings.Contains(got, "\n\nBASIC TOOLS (always available, no loading needed):\n- tool `python_exec`: run python") {
		t.Errorf("工具段不符: %s", got)
	}
	if !strings.Contains(got, "描描") || runeLen(got) > 400 {
		t.Errorf("长描述未按 130 字符截断: %d", runeLen(got))
	}
}

func TestRenderCapabilities_退化为BasicTools(t *testing.T) {
	for _, tc := range []struct {
		name string
		src  CapabilitySource
	}{
		{"nil source", nil},
		{"空能力", &fakeCapabilitySource{}},
		{"全错误", &fakeCapabilitySource{skillsErr: errors.New("x"), toolsErr: errors.New("y")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := RenderCapabilities(context.Background(), tc.src)
			for _, want := range []string{"tool `bash`", "tool `read_file`", "tool `python_exec`", "tool `web_search`"} {
				if !strings.Contains(got, want) {
					t.Errorf("退化 BASIC_TOOLS 缺 %s: %s", want, got)
				}
			}
		})
	}
}

func TestListCapabilityNames_与Text解析(t *testing.T) {
	src := &fakeCapabilitySource{
		skills: []CapabilityInfo{{Name: "chart"}},
		tools:  []CapabilityInfo{{Name: "bash"}, {Name: ""}},
	}
	names := ListCapabilityNames(context.Background(), src)
	if len(names) != 2 || !names["chart"] || !names["bash"] {
		t.Errorf("names = %v", names)
	}
	parsed := ParseCapabilityNamesFromText("cap `a`, `b` and `a`")
	if len(parsed) != 2 || !parsed["a"] || !parsed["b"] {
		t.Errorf("parsed = %v", parsed)
	}
	for _, text := range []string{"", "no backticks"} {
		fallback := ParseCapabilityNamesFromText(text)
		if len(fallback) != len(BasicTools) || !fallback["bash"] {
			t.Errorf("回退集合不符 (%q): %v", text, fallback)
		}
	}
	emptyNames := ListCapabilityNames(context.Background(), nil)
	if len(emptyNames) != len(BasicTools) || !emptyNames["bash"] {
		t.Errorf("nil source ListCapabilityNames 应回退 BASIC_TOOLS")
	}
}
