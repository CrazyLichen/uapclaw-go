//go:build integration

// Package message_queue 提供 Pulsar 消息队列与真实 broker 的集成测试。
//
// 被测边界是真实 Pulsar 服务（apachepulsar/pulsar standalone）：
// 用例通过 PULSAR_URL 连接真实 broker，验证 客户端建连 → 订阅 → 生产
// → 消费 → ack 的完整链路（fake 单测无法覆盖网络/协议层）。
//
// 运行方式：CI integration-test job 以 services 起 pulsar 容器并注入
// PULSAR_URL；本地无 broker 时 PULSAR_URL 为空即 Skip。
package message_queue
