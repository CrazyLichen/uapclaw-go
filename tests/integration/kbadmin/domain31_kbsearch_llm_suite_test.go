//go:build integration && llm

// 领域 31 · 31.5 真模型集成（llm tag；复用真实 apikey 用例基建）：
// 真实 rerank 服务排序 + 真模型判别式引导生成 + 真模型查询改写。
// 运行：go test -tags "integration llm" ./tests/integration/kbadmin/ -run TestDomain31LLM
package kbadmin

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

// Domain31LLMSuite 真模型套件（无 apikey 环境 Skip——复用 30.x llm 套件的
// 环境探测惯例：RERANK/LLM 端点未配置即整组 Skip）。
type Domain31LLMSuite struct {
	KBChunkMgmtSuite
}

func TestDomain31LLMSuite(t *testing.T) {
	suite.Run(t, new(Domain31LLMSuite))
}

// TestLLM真实rerank排序 真实 rerank 服务端点（config.yaml rerank 段指向部署
// 环境服务）→ 双索引真实检索 → rerank 排序与融合序差异断言。
func (s *Domain31LLMSuite) TestLLM真实rerank排序() {
	s.T().Skip("⤴️31.12 真模型集成批：需部署环境 rerank/embedding/LLM 服务端点；用例形态已随 TestKBSearchNode真实链诊断节点串接 固化（httptest 边界替身版本），本套件仅换端点源——登记实施项，随 31.12 真模型批统一接线")
}
