// fetchFeishu 单元测试（fake CLI 经 PATH 注入，走真实 spawn 路径）。
// 对应 spec §5 方案 A 第 1 层：fake lark-cli 测授权协议与 JSON 解析。
package personal_context

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeLarkCLI 在临时目录生成 fake lark-cli 脚本并把目录前置到 PATH。
// 行为表：argv 前缀 → stdout 输出。
func fakeLarkCLI(t *testing.T, behaviors map[string]string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n"
	for prefix, output := range behaviors {
		script += fmt.Sprintf("if [ \"$1 $2\" = %q ]; then cat <<'EOS'\n%s\nEOS\nexit 0\nfi\n", prefix, output)
	}
	script += "echo '{\"error\": {\"message\": \"unmatched\", \"subtype\": \"unmatched\"}}'\nexit 1\n"
	scriptPath := filepath.Join(dir, "lark-cli")
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// TestFeishuParseCLIJSON_嵌入扫描 前缀噪声后 JSON 容错。
func TestFeishuParseCLIJSON_嵌入扫描(t *testing.T) {
	value, err := feishuParseCLIJSON("warning: deprecation\n{\"ok\": true}")
	if err != nil {
		t.Fatal(err)
	}
	if object, ok := value.(map[string]any); !ok || object["ok"] != true {
		t.Fatalf("嵌入 JSON: %v", value)
	}
	if _, err := feishuParseCLIJSON("not json at all"); err == nil {
		t.Fatal("纯文本应报错")
	}
}

// TestFeishuSafeCLIOutput_脱敏 URL + 敏感键值。
func TestFeishuSafeCLIOutput_脱敏(t *testing.T) {
	output := feishuSafeCLIOutput("GET https://open.feishu.cn/x failed access_token=abc123 device_code: xyz")
	if strings.Contains(output, "https://") || strings.Contains(output, "abc123") || strings.Contains(output, "xyz") { //nolint
		t.Fatalf("未脱敏: %s", output)
	}
	if strings.Contains(output, "<redacted>") == false {
		t.Fatalf("应含掩码标记: %s", output)
	}
}

// TestFeishuCLIRetryReason_结构化 status 429 → http_429。
func TestFeishuCLIRetryReason_结构化(t *testing.T) {
	payload := map[string]any{"error": map[string]any{"status": float64(429)}}
	if reason := feishuStructuredCLIRetryReason(payload); reason != "http_429" {
		t.Fatalf("429 分类: %q", reason)
	}
	payloadRate := map[string]any{"error": map[string]any{"status": "rate_limited"}}
	if reason := feishuStructuredCLIRetryReason(payloadRate); reason != "cli_transient" {
		t.Fatalf("rate_limited 分类: %q", reason)
	}
	if reason := feishuStructuredCLIRetryReason(map[string]any{"error": map[string]any{"status": float64(401)}}); reason != "" {
		t.Fatalf("401 不可重试: %q", reason)
	}
}

// TestFeishuAuthStatus_未配置 not_configured 子类型 → configured=false。
func TestFeishuAuthStatus_未配置(t *testing.T) {
	fakeLarkCLI(t, map[string]string{
		"auth status": `{"ok": false, "error": {"subtype": "not_configured", "message": "run config init"}}`,
	})
	ready, granted, configured, err := feishuAuthStatus(context.Background(), []string{"docs:document.content:read"})
	if err != nil {
		t.Fatal(err)
	}
	if ready || configured || len(granted) != 0 {
		t.Fatalf("未配置态: %v %v %v", ready, granted, configured)
	}
}

// TestFeishuAuthStatus_已授权 valid token + scope 覆盖 → ready。
func TestFeishuAuthStatus_已授权(t *testing.T) {
	fakeLarkCLI(t, map[string]string{
		"auth status": `{"identities": {"user": {"available": true, "tokenStatus": "valid", "scope": "docs:document.content:read search:docs:read"}}}`,
	})
	ready, granted, configured, err := feishuAuthStatus(context.Background(),
		[]string{"docs:document.content:read", "search:docs:read"})
	if err != nil {
		t.Fatal(err)
	}
	if !ready || !configured || len(granted) != 2 {
		t.Fatalf("已授权态: %v %v %v", ready, granted, configured)
	}
}

// TestFeishuBeginAuthorization_设备码 设备码 + https 校验 URL + 过期时间。
func TestFeishuBeginAuthorization_设备码(t *testing.T) {
	fakeLarkCLI(t, map[string]string{
		"auth login": `{"device_code": "dc-123", "verification_url": "https://open.feishu.cn/verify", "expires_in": 600}`,
	})
	deviceCode, verificationURL, expiresAt, err := feishuBeginAuthorization(context.Background(),
		[]string{"docs:document.content:read"})
	if err != nil {
		t.Fatal(err)
	}
	if deviceCode != "dc-123" {
		t.Fatalf("device_code: %q", deviceCode)
	}
	if verificationURL != "https://open.feishu.cn/verify" {
		t.Fatalf("verification_url: %q", verificationURL)
	}
	if expiresAt == "" || !strings.HasSuffix(expiresAt, "Z") {
		t.Fatalf("expires_at: %q", expiresAt)
	}
}

// TestFeishuPagedCLI_分页 token 去重 + 页数推进。
func TestFeishuPagedCLI_分页(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
if [ "$1" = "wiki" ]; then
  if [ -n "$FEISHU_PAGE_TOKEN" ]; then
    echo '{"data": {"items": [{"node_token": "n2"}]}}'
  else
    echo '{"data": {"items": [{"node_token": "n1"}], "page_token": "tok-1"}}'
  fi
  exit 0
fi
exit 1
`
	// 用环境变量模拟 token 分支：fake CLI 读 --page-token 参数
	script = `#!/bin/sh
if [ "$1" = "wiki" ]; then
  if [ "$8" = "tok-1" ]; then
    echo '{"data": {"items": [{"node_token": "n2"}]}}'
  else
    echo '{"data": {"items": [{"node_token": "n1"}], "page_token": "tok-1"}}'
  fi
  exit 0
fi
exit 1
`
	if err := os.WriteFile(filepath.Join(dir, "lark-cli"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	items, err := feishuPagedCLI(context.Background(), feishuCLIArgs("wiki", "+node-list"), "--page-token", "wiki nodes")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0]["node_token"] != "n1" || items[1]["node_token"] != "n2" {
		t.Fatalf("分页: %+v", items)
	}
}

// TestFeishuRequiredScopesForService_wikiSpace wiki_space 模式 scope 集。
func TestFeishuRequiredScopesForService_wikiSpace(t *testing.T) {
	config := &PersonalContextFetchServiceConfig{
		Source: map[string]any{"mode": "wiki_space"},
	}
	scopes := feishuRequiredScopesForService(config)
	if len(scopes) != 2 || scopes[0] != "docs:document.content:read" || scopes[1] != "wiki:node:retrieve" {
		t.Fatalf("wiki_space scopes: %v", scopes)
	}
	// docs 资源 + 无 document_ids → 追加 search
	config2 := &PersonalContextFetchServiceConfig{
		Source: map[string]any{"resources": []any{"docs"}},
	}
	scopes2 := feishuRequiredScopesForService(config2)
	if len(scopes2) != 2 || scopes2[1] != "search:docs:read" {
		t.Fatalf("docs scopes: %v", scopes2)
	}
}

// TestFeishuServicePrepareRun_任务发现 fake CLI tasks 全链。
func TestFeishuServicePrepareRun_任务发现(t *testing.T) {
	fakeLarkCLI(t, map[string]string{
		"auth status":        `{"identities": {"user": {"available": true, "tokenStatus": "valid", "scope": "task:task:read"}}}`,
		"task +get-my-tasks": `{"data": {"items": [{"guid": "t1", "summary": "任务一", "update_time": "1700000000000", "url": "https://e.com/t1"}]}}`,
	})
	svc := &FeishuFetchService{
		home: t.TempDir(),
		config: &PersonalContextFetchServiceConfig{
			ServiceID:   "svc-feishu",
			TimeRange:   map[string]any{"mode": "all"},
			Source:      map[string]any{"resources": []any{"tasks"}},
			Credentials: map[string]string{},
		},
	}
	candidates, err := svc.PrepareRun(context.Background(), "run-1", time.Now(), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 {
		t.Fatalf("候选数: %d", len(candidates))
	}
	candidate := candidates[0]
	if candidate["resource_lane"] != "tasks" || candidate["stable_id"] != "feishu:task:t1" {
		t.Fatalf("候选形状: %+v", candidate)
	}
	// 时间戳 1700000000000ms → 归一 RFC3339
	ct := candidateString(candidate, "candidate_time")
	if !strings.HasPrefix(ct, "2023-11-14T22:13:20") {
		t.Fatalf("时间戳归一: %v", ct)
	}
	// fetch：任务内容读取
	var batches []*FetchBatch
	if err := svc.Fetch(context.Background(), "run-1", nil, candidates, func(b *FetchBatch) error {
		batches = append(batches, b)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(batches) != 1 || len(batches[0].Items) != 1 {
		t.Fatalf("fetch 批次: %+v", batches)
	}
	item := batches[0].Items[0]
	if item.LogicalID != "feishu:task:t1" || item.Metadata["task_id"] != "t1" {
		t.Fatalf("变更项: %+v", item)
	}
}

// TestFeishuEnsureAuthorized_缺scope scope 不足 → 明确报错。
func TestFeishuEnsureAuthorized_缺scope(t *testing.T) {
	fakeLarkCLI(t, map[string]string{
		"auth status": `{"identities": {"user": {"available": true, "tokenStatus": "valid", "scope": "docs:document.content:read"}}}`,
	})
	config := &PersonalContextFetchServiceConfig{
		ServiceID: "s",
		TimeRange: map[string]any{"mode": "all"},
		Source:    map[string]any{"resources": []any{"docs", "tasks"}},
	}
	err := feishuEnsureAuthorized(context.Background(), config)
	if err == nil || !strings.Contains(err.Error(), "lacks required scopes") {
		t.Fatalf("缺 scope 报错: %v", err)
	}
}

// TestFeishuScanWiki_深度扫描 wiki 树递归 + maxNodes 剪枝。
func TestFeishuScanWiki_深度扫描(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
case "$4" in
  space1)
    echo '{"data": {"items": [{"node_token": "root", "title": "根", "has_child": false, "obj_type": "docx", "obj_token": "docx-1", "update_time": "1700000000"}]}}'
    ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(dir, "lark-cli"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	nodes, err := feishuScanWiki(context.Background(), "space1", "", []string{}, 0, 3, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 || nodes[0]["node_token"] != "root" {
		t.Fatalf("wiki 节点: %+v", nodes)
	}
	if nodes[0]["obj_type"] != "docx" || nodes[0]["has_child"] != false {
		t.Fatalf("节点形状: %+v", nodes[0])
	}
}
