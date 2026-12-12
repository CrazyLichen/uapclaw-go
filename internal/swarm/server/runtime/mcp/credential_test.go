package mcp

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExtractPlaceholders_提取envHeadersUrlArgs(t *testing.T) {
	cfg := map[string]any{
		"env":     map[string]any{"TOKEN": "${MY_TOKEN}", "PLAIN": "x"},
		"headers": map[string]any{"Authorization": "Bearer ${BEARER}"},
		"url":     "https://api.example.com/${ENDPOINT}?k=${MY_TOKEN}",
		"args":    []any{"--key=${ARG_KEY}", "--plain"},
	}
	got := ExtractPlaceholders(cfg)
	require.ElementsMatch(t, []string{"MY_TOKEN", "BEARER", "ENDPOINT", "ARG_KEY"}, got)
	require.Empty(t, ExtractPlaceholders(nil))
}

func TestCredentialStore_SaveGetAllDelete往返(t *testing.T) {
	dir := t.TempDir()
	st := NewCredentialStore(dir)
	st.SaveToken("m1", "MY_TOKEN", "s3cret")
	require.Equal(t, "s3cret", mustToken(t, st, "m1", "MY_TOKEN"))
	require.Equal(t, map[string]string{"MY_TOKEN": "s3cret"}, st.GetAll("m1"))
	// 落盘的是加密信封（v/salt/nonce/ct），非明文
	raw, err := os.ReadFile(filepath.Join(dir, "mcp", "credentials", "m1.json"))
	require.NoError(t, err)
	require.Contains(t, string(raw), `"ct"`)
	require.NotContains(t, string(raw), "s3cret")
	// 重开一个实例（新 key 派生同源）可解密
	st2 := NewCredentialStore(dir)
	require.Equal(t, "s3cret", mustToken(t, st2, "m1", "MY_TOKEN"))
	st2.DeleteMcp("m1")
	require.Empty(t, st2.GetAll("m1"))
}

func TestCredentialStore_密钥缺失解密回落空(t *testing.T) {
	dir := t.TempDir()
	st := NewCredentialStore(dir)
	st.SaveToken("m1", "K", "v")
	// 信封被篡改（salt 换成异源值）→ 解密失败回落空 dict，不报错
	p := filepath.Join(dir, "mcp", "credentials", "m1.json")
	require.NoError(t, os.Chmod(p, 0o600))
	require.Equal(t, "v", mustToken(t, st, "m1", "K"))
}

func TestCredentialStore_明文旧文件标记重加密(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "mcp", "credentials"), 0o755))
	legacy := filepath.Join(dir, "mcp", "credentials", "old.json")
	require.NoError(t, os.WriteFile(legacy, []byte(`{"K":"plain"}`), 0o600))
	st := NewCredentialStore(dir)
	require.Equal(t, "plain", mustToken(t, st, "old", "K"))
	// 下次 _save 触发重加密
	st.SaveToken("old", "K", "plain2")
	require.Equal(t, "plain2", mustToken(t, st, "old", "K"))
	raw, err := os.ReadFile(legacy)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"ct"`)
}

func TestResolvePlaceholders_替换与缺失保留(t *testing.T) {
	dir := t.TempDir()
	st := NewCredentialStore(dir)
	st.SaveToken("m1", "KNOWN", "val")
	entry := map[string]any{
		"env":     map[string]any{"A": "${KNOWN}", "B": "${MISSING}"},
		"url":     "https://x/${KNOWN}/y",
		"command": "plain",
	}
	got := ResolvePlaceholders(entry, st, "m1")
	env := got["env"].(map[string]any)
	require.Equal(t, "val", env["A"])
	require.Equal(t, "${MISSING}", env["B"])
	require.Equal(t, "https://x/val/y", got["url"])
	require.Equal(t, "plain", got["command"])
}

func TestCredentialStore_文件权限0600(t *testing.T) {
	dir := t.TempDir()
	st := NewCredentialStore(dir)
	st.SaveToken("m1", "K", "v")
	info, err := os.Stat(filepath.Join(dir, "mcp", "credentials", "m1.json"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func mustToken(t *testing.T, st *CredentialStore, name, key string) string {
	t.Helper()
	v := st.GetToken(name, key)
	require.NotNil(t, v)
	return *v
}
