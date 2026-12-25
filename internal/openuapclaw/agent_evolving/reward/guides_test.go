package reward

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestByKeywords_游戏任务命中game 测试关键词匹配（guides.py:40-53）。
func TestByKeywords_游戏任务命中game(t *testing.T) {
	t.Setenv("REWARD_HOME", t.TempDir())
	chosen, undecided := ByKeywords("做一个 html5 game 小游戏", map[string]any{})
	require.Len(t, chosen, 1)
	assert.Equal(t, "game", chosen[0].Name)
	assert.Empty(t, undecided, "内嵌三份 guide 均带 keywords → 无待定")
}

// TestByKeywords_无命中返回空 测试零命中（guides.py:40-53）。
func TestByKeywords_无命中返回空(t *testing.T) {
	t.Setenv("REWARD_HOME", t.TempDir())
	chosen, _ := ByKeywords("写一份周报 markdown", map[string]any{})
	assert.Empty(t, chosen)
}

// TestAsText_拼接与限长 测试 as_text（guides.py:78-81）。
func TestAsText_拼接与限长(t *testing.T) {
	t.Setenv("REWARD_HOME", t.TempDir())
	chosen, _ := ByKeywords("绘本 picture book 任务", map[string]any{})
	require.Len(t, chosen, 1)
	text := AsText(chosen)
	assert.Contains(t, text, "## Guide: picture_book")
	assert.LessOrEqual(t, len([]rune(text)), GuideLimit)
	long := []Guide{{Name: "x", Body: strings.Repeat("字", GuideLimit+10)}}
	assert.Len(t, []rune(AsText(long)), GuideLimit)
}
