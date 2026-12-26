// PAT 网络验证 + Core 授权链单元测试。
// 对应 Python 锚：host_api.py:654-760 PAT；personal_context.py 授权投影。
package personalcontext

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corepc "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/personal_context"
)

// overrideUserURL 将 provider 端点重写进 httptest 上游。
func overrideUserURL(t *testing.T, provider string, upstream *httptest.Server) {
	t.Helper()
	original := RepositoryUserURLForTest(provider)
	SetRepositoryUserURLForTest(provider, upstream.URL+"/user")
	t.Cleanup(func() { SetRepositoryUserURLForTest(provider, original) })
}

// TestValidateRepositoryPat_双端点 200/401/超限/非法载荷。
func TestValidateRepositoryPat_双端点(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/user", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			return
		}
		_, _ = w.Write([]byte(`{"login": "octo", "name": "Octo Cat"}`))
	})
	upstream := httptest.NewServer(mux)
	defer upstream.Close()
	overrideUserURL(t, "github", upstream)

	account, herr := validateRepositoryPat(context.Background(), "github", "tok")
	if herr != nil {
		t.Fatal(herr)
	}
	if account["login"] != "octo" || account["display_name"] != "Octo Cat" {
		t.Fatalf("account: %+v", account)
	}

	// 401 → credentials_invalid
	_, herr = validateRepositoryPat(context.Background(), "github", "bad")
	if herr == nil || herr.Reason != "credentials_invalid" {
		t.Fatalf("401: %v", herr)
	}

	// 未知 provider → authorization_unsupported
	_, herr = validateRepositoryPat(context.Background(), "unknown", "tok")
	if herr == nil || herr.Reason != "authorization_unsupported" {
		t.Fatalf("unknown provider: %v", herr)
	}
}

// TestValidateRepositoryPat_响应超限 Content-Length 超 1MiB 拒绝。
func TestValidateRepositoryPat_响应超限(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "2097152")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer upstream.Close()
	overrideUserURL(t, "gitcode", upstream)
	_, herr := validateRepositoryPat(context.Background(), "gitcode", "tok")
	if herr == nil || herr.Reason != "authorization_failed" {
		t.Fatalf("超限: %v", herr)
	}
}

// TestValidateRepositoryPatForWrite_包装 异常收敛 credentials_invalid + 文案。
func TestValidateRepositoryPatForWrite_包装(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
	}))
	defer upstream.Close()
	overrideUserURL(t, "github", upstream)
	_, herr := validateRepositoryPatForWrite(context.Background(), "github", "bad")
	if herr == nil || herr.Reason != "credentials_invalid" || !strings.Contains(herr.Msg, "github credential verification failed") {
		t.Fatalf("包装: %v", herr)
	}
}

// fakeLarkCLIHost 在临时目录生成 fake lark-cli 并前置 PATH。
func fakeLarkCLIHost(t *testing.T, output string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\ncat <<'EOS'\n" + output + "\nEOS\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "lark-cli"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// newTestCore 构造带 feishu 配置的 Core（缝1 空表 + home 临时目录）。
func newTestCore(t *testing.T) *corepc.PersonalContext {
	t.Helper()
	core := corepc.NewPersonalContext(t.TempDir(), nil)
	config, err := corepc.ConfigFromDict(map[string]any{
		"collection_enabled": false,
		"fetch_services":     []any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := core.SetConfiguration(config); err != nil {
		t.Fatal(err)
	}
	return core
}

// TestCoreGetAuthorizationStatus_未授权 未授权态投影。
func TestCoreGetAuthorizationStatus_未授权(t *testing.T) {
	fakeLarkCLIHost(t, `{"identities": {"user": {"available": false, "tokenStatus": "none", "scope": ""}}}`)
	core := newTestCore(t)
	result, err := core.GetAuthorizationStatus("feishu")
	if err != nil {
		t.Fatal(err)
	}
	if result["state"] != "not_authorized" {
		t.Fatalf("state: %v", result["state"])
	}
	if result["provider"] != "feishu" {
		t.Fatalf("provider: %v", result["provider"])
	}
}

// TestCoreGetAuthorizationStatus_已授权 scope 全齐 → authorized。
func TestCoreGetAuthorizationStatus_已授权(t *testing.T) {
	fakeLarkCLIHost(t, `{"identities": {"user": {"available": true, "tokenStatus": "valid", "scope": "docs:document.content:read search:docs:read task:task:read calendar:calendar.event:read wiki:node:retrieve drive:file:download"}}}`)
	core := newTestCore(t)
	result, err := core.GetAuthorizationStatus("feishu")
	if err != nil {
		t.Fatal(err)
	}
	if result["state"] != "authorized" {
		t.Fatalf("state: %v", result["state"])
	}
}

// TestCoreAuthorizeProvider_非feishu 拒绝。
func TestCoreAuthorizeProvider_非feishu(t *testing.T) {
	core := newTestCore(t)
	if _, err := core.AuthorizeProvider(context.Background(), "github", false); err == nil {
		t.Fatal("非 feishu 应拒绝")
	}
}

// TestCoreGetAuthorizationStatus_未配置 Core 无配置 → stateError。
func TestCoreGetAuthorizationStatus_未配置(t *testing.T) {
	core := corepc.NewPersonalContext(t.TempDir(), nil)
	if _, err := core.GetAuthorizationStatus("feishu"); err == nil {
		t.Fatal("未配置应报错")
	}
}
