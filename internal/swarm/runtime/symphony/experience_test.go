package symphony

import "testing"

// TestParseRecipeReference 一比一断言（对齐 experience.py:61-73 与其单测语义）。
func TestParseRecipeReference(t *testing.T) {
	cases := []struct {
		name       string
		recipeID   any
		rawVersion any
		wantID     string
		wantVer    int
		wantErr    string
	}{
		{"合法int版本", "recipe-a", 3, "recipe-a", 3, ""},
		{"合法字符串版本", "recipe-a", "2", "recipe-a", 2, ""},
		{"id空白strip", "  recipe-b  ", 1, "recipe-b", 1, ""},
		{"bool版本拒绝", "r", true, "", 0, "invalid_recipe_version"},
		{"float版本拒绝", "r", 1.5, "", 0, "invalid_recipe_version"},
		// Go JSON 数字统一 float64：整值 float64 承载 Python int 整数（D-16.11-1）
		{"float整值版本接受", "recipe-a", float64(2), "recipe-a", 2, ""},
		{"map版本拒绝", "r", map[string]any{}, "", 0, "invalid_recipe_version"},
		{"非数字串拒绝", "r", "abc", "", 0, "invalid_recipe_version"},
		{"version零拒绝", "r", 0, "", 0, "invalid_recipe"},
		{"负版本拒绝", "r", -1, "", 0, "invalid_recipe"},
		{"负版本字符串拒绝", "r", "-1", "", 0, "invalid_recipe"},
		{"空id拒绝", "", 1, "", 0, "invalid_recipe"},
		{"nil id拒绝", nil, 1, "", 0, "invalid_recipe"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id, version, err := ParseRecipeReference(tc.recipeID, tc.rawVersion)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("err = %v, want %s", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if id != tc.wantID || version != tc.wantVer {
				t.Fatalf("got (%q,%d), want (%q,%d)", id, version, tc.wantID, tc.wantVer)
			}
		})
	}
}
