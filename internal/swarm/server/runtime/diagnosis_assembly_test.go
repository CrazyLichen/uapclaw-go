package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin"
)

// setupAssemblyTestConfig 临时数据目录 + config.yaml embed 段 + httptest 假 embedding
// 端点（31.9 集成套件 SetupSuite 同款真实链形态：embedding 端点是协议边界替身，
// 检索/存储/装配全真实，禁替身纪律允许）。
func setupAssemblyTestConfig(t *testing.T) {
	t.Helper()
	embedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		data := make([]map[string]any, len(req.Input))
		for i := range req.Input {
			data[i] = map[string]any{"index": i, "embedding": []float64{0.1, 0.2, 0.3, 0.4}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "model": "test-embed"})
	}))
	t.Cleanup(embedSrv.Close)

	dataDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dataDir, "config"), 0o755))
	yaml := fmt.Sprintf(`workspace:
  path: %s
embed:
  embed_api_key: k-embed
  embed_base_url: %s
  embed_model: test-embed
models:
  defaults: []
`, dataDir, embedSrv.URL)
	require.NoError(t, os.WriteFile(filepath.Join(dataDir, "config", "config.yaml"), []byte(yaml), 0o644))
	t.Setenv("UAPCLAW_DATA_DIR", dataDir)
	pathutil.ResetCache()
	t.Cleanup(pathutil.ResetCache)
}

// newAssemblyTestDomain 构造真实链 kbadmin Domain（真实 SQLite + 真实 Chroma
// 本地向量库，临时目录隔离；与 kbadmin 套件同款组件，禁替身）。
func newAssemblyTestDomain(t *testing.T) *kbadmin.Domain {
	t.Helper()
	setupAssemblyTestConfig(t)
	dir := t.TempDir()
	st, err := kbadmin.OpenStore(filepath.Join(dir, "kbadmin.db"))
	require.NoError(t, err)
	t.Cleanup(func() { st.Close() })
	d, err := kbadmin.NewDomain(st, kbadmin.NewRetrievalKBFactory(filepath.Join(dir, "collections")))
	require.NoError(t, err)
	t.Cleanup(d.Stop)
	return d
}

// TestAssembleDiagnosisWorkflow_系统库先行 诊断域装配入口：先幂等 upsert 两系统库
// （工单首问前库必就绪），再成图返回装配产物（31.10 拍板 6：触发权归属诊断域）。
func TestAssembleDiagnosisWorkflow_系统库先行(t *testing.T) {
	d := newAssemblyTestDomain(t)

	asm, err := AssembleDiagnosisWorkflow(context.Background(), d, diagstate.LoadWorkflowConfig(""))
	require.NoError(t, err)
	require.NotNil(t, asm)
	require.NotNil(t, asm.Workflow)

	// 系统库就绪断言（真实 DAO 回查，非仅无错）
	hist, err := d.KB.Get(kbadmin.SystemHistoryKBID)
	require.NoError(t, err)
	assert.Equal(t, "document", hist.Type)
	assert.True(t, hist.Sealed)
	biz, err := d.KB.Get(kbadmin.SystemBusinessKBID)
	require.NoError(t, err)
	assert.True(t, biz.Readonly)

	// 幂等：二次装配不重建不报错
	asm2, err := AssembleDiagnosisWorkflow(context.Background(), d, diagstate.LoadWorkflowConfig(""))
	require.NoError(t, err)
	require.NotNil(t, asm2.Workflow)
	hist2, err := d.KB.Get(kbadmin.SystemHistoryKBID)
	require.NoError(t, err)
	assert.Equal(t, hist.CreatedAt, hist2.CreatedAt, "指纹一致应跳过重建")
}
