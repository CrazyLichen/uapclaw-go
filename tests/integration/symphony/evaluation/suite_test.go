//go:build integration

package symphonyevaluation

import (
	"testing"

	"github.com/stretchr/testify/suite"

	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// EvaluationChainSuite 16.9 评估包集成套件入口。
type EvaluationChainSuite struct {
	isuite.BaseIntegrationSuite
}

// TestEvaluationChainSuite 套件入口（audit 门禁要求 suite.Run）。
func TestEvaluationChainSuite(t *testing.T) {
	suite.Run(t, new(EvaluationChainSuite))
}

// SetupSuite 初始化基础套件。
func (s *EvaluationChainSuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()
}

// TearDownSuite 清理基础套件。
func (s *EvaluationChainSuite) TearDownSuite() {
	s.BaseIntegrationSuite.TearDownSuite()
}
