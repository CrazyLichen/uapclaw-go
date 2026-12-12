package mcp

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoadJson_文件缺失返回nil(t *testing.T) {
	got := LoadJson(filepath.Join(t.TempDir(), "absent.json"))
	require.Nil(t, got)
}

func TestLoadJson_非dict返回nil(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.json")
	require.NoError(t, os.WriteFile(p, []byte("[1,2]"), 0o600))
	require.Nil(t, LoadJson(p))
}

func TestLoadJson_畸形JSON返回nil(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "bad.json")
	require.NoError(t, os.WriteFile(p, []byte("{oops"), 0o600))
	require.Nil(t, LoadJson(p))
}

func TestLoadJson_正常dict返回map(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "ok.json")
	require.NoError(t, os.WriteFile(p, []byte(`{"a":1}`), 0o600))
	require.Equal(t, map[string]any{"a": float64(1)}, LoadJson(p))
}

func TestHasSkillFile_SKILLmd存在与否(t *testing.T) {
	dir := t.TempDir()
	require.False(t, HasSkillFile(dir))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\n---\n"), 0o600))
	require.True(t, HasSkillFile(dir))
}
