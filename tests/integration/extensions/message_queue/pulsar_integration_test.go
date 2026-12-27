//go:build integration

package message_queue_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/config"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/drunner/dmessage_queue"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/message_queue"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// PulsarSuite Pulsar 消息队列集成测试套件。
// 真实 broker 由 CI integration-test job 的 services 容器提供（PULSAR_URL）。
type PulsarSuite struct {
	isuite.BaseIntegrationSuite
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestPulsarSuite 运行 Pulsar 集成测试套件。
func TestPulsarSuite(t *testing.T) {
	suite.Run(t, new(PulsarSuite))
}

// TestPulsarMessageQueue_真实收发 验证真实 Pulsar 端的完整链路：
// 客户端建连 → 订阅 → 生产 → 消费 → 反序列化 → handler 收到完整消息。
//
// 运行方式（CI 自动设置 PULSAR_URL）：
//
//	PULSAR_URL=pulsar://localhost:6650 go test -tags=integration ./tests/integration/extensions/message_queue/...
//
// 回归（T-01）：原用例在 internal 包下、CI 只跑 tests/integration，且未设
// PULSAR_URL → 永不执行；plan 已标 ✅ 但真实传输层从未验证过。
func (s *PulsarSuite) TestPulsarMessageQueue_真实收发() {
	url := os.Getenv("PULSAR_URL")
	if url == "" {
		s.T().Skip("未设置 PULSAR_URL，跳过真实 Pulsar 测试")
	}

	topic := "persistent://public/default/uapclaw-9.83-test"

	q := message_queue.NewMessageQueuePulsar(config.NewPulsarConfig(url))
	q.Start()
	// isRunning 非导出：以「订阅成功」作为建连成功的可观察信号
	defer func() {
		if err := q.Stop(context.Background()); err != nil {
			s.T().Logf("Stop 报错: %v", err)
		}
	}()

	sub, err := q.Subscribe(topic)
	s.Require().NoError(err, "Pulsar 客户端启动失败，检查 PULSAR_URL 是否可达")

	received := make(chan map[string]any, 1)
	sub.SetMessageHandler(func(ctx context.Context, payload map[string]any) (any, error) {
		received <- payload
		return nil, nil
	})
	sub.Activate()

	msg := dmessage_queue.NewDmqRequestMessage(map[string]any{"q": "integration"})
	msg.MessageID = "it-1"
	msg.ReplyTopic = "reply.t"
	s.Require().NoError(q.Produce(context.Background(), topic, msg))

	select {
	case payload := <-received:
		s.Equal("reply.t", payload["reply_topic"])
		s.Equal("DmqRequestMessage", payload["__class__"])
	case <-time.After(10 * time.Second):
		s.FailNow("10s 内未收到消息")
	}
}
