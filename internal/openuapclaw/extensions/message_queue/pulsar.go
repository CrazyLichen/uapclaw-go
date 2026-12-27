package message_queue

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/config"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/drunner/dmessage_queue"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/message_queue"
)

// ──────────────────────────── 结构体 ────────────────────────────

// producerEntry producer LRU 链表节点载荷
type producerEntry struct {
	// topic 该 producer 对应的 topic
	topic string
	// producer 生产者窄接口
	producer pulsarProducerAPI
}

// MessageQueuePulsar Pulsar 消息队列封装。
// Python: MessageQueuePulsar(MessageQueueBase)
type MessageQueuePulsar struct {
	// url Pulsar 服务地址
	url string
	// maxWorkers 工作线程数（仅保存，Go 侧不消费，偏差 D1）
	maxWorkers int
	// maxProducers producer LRU 容量上限
	maxProducers int
	// client Pulsar 客户端窄接口
	client pulsarClientAPI
	// startClient 建客户端钩子，便于测试注入
	startClient func(url string) (pulsarClientAPI, error)
	// producers topic → LRU 链表节点
	producers map[string]*list.Element
	// producerOrder producer LRU 顺序（Front 最旧）
	producerOrder *list.List
	// subs topic → 订阅
	subs map[string]*PulsarSubscription
	// mu 保护 client/running/producers/producerOrder/subs（单锁，偏差 D2）
	//
	// 纪律：client 与 running 一律在本锁内读写；任何使用 client 的临界区
	// （Subscribe 建 consumer、getOrCreateProducer 建 producer）进入后必须重新判空，
	// 不能依赖入口那一次 running 检查（检查与使用之间 Stop 可能已把 client 置 nil）。
	mu sync.Mutex
	// running 是否运行中（受 mu 保护，不再单独做原子变量）
	running bool
	// sendWG 在途 Send 计数：Stop 在关闭 client 前等待它们结束，
	// 避免关闭期把在途发送断掉造成假失败（Python executor.shutdown(wait=True) 语义）。
	sendWG sync.WaitGroup
	// lastStartError 最近一次 Start 建客户端失败的 error（T-05d）；
	// 受 mu 保护。Start 无返回值（接口约束），调用方用它感知启动失败。
	lastStartError error
}

// PulsarSubscription Pulsar topic 订阅。
// Python: PulsarSubscription(SubscriptionBase)
type PulsarSubscription struct {
	// topic 订阅的 topic 名
	topic string
	// consumer Pulsar 消费者窄接口
	consumer pulsarConsumerAPI
	// handler 消息处理回调
	handler func(ctx context.Context, payload map[string]any) (any, error)
	// handlerMu 保护 handler
	handlerMu sync.RWMutex
	// stateMu 保护 cancel/done
	stateMu sync.Mutex
	// cancel 消费 goroutine 取消函数
	cancel context.CancelFunc
	// done 消费 goroutine 退出信号
	done chan struct{}
	// active 是否活跃
	active atomic.Bool
}

// ──────────────────────────── 常量 ────────────────────────────

// MaxProducers producer LRU 容量上限。
// Python: MessageQueuePulsar.MAX_PRODUCERS = 10000
const MaxProducers = 10000

// DefaultSubscriptionName 默认订阅名。
// Python: MessageQueuePulsar.DEFAULT_SUBSCRIPTION_NAME = "default"
const DefaultSubscriptionName = "default"

// logComponent 日志组件标识
const logComponent = logger.ComponentAgentCore

// receiveTimeout 单次 Receive 的超时时间。
// Python: consumer.receive(timeout_millis=1000)
const receiveTimeout = time.Second

// dlqMaxDeliveries 失败消息最大投递次数，超过后进死信队列（T-02）。
const dlqMaxDeliveries = 5

// dlqSuffix 死信 topic 后缀（约定式 <topic>-DLQ）。
const dlqSuffix = "-DLQ"

// nackRedeliveryDelay Nack 后重投延迟（T-02）。
const nackRedeliveryDelay = time.Second

// receiveErrorBackoffMin 非超时 Receive 错误的初始退避（T-03）。
const receiveErrorBackoffMin = 100 * time.Millisecond

// receiveErrorBackoffMax 非超时 Receive 错误的最大退避（T-03）。
const receiveErrorBackoffMax = 5 * time.Second

// deactivateWaitTimeout Deactivate 等待消费 goroutine 退出的上限。
// 超过后记 Warn 并返回（goroutine 留在后台），避免 handler 卡死时
// Unsubscribe/Stop 永久阻塞。对齐 Python deactivate 的 asyncio.wait_for 语义。
const deactivateWaitTimeout = 5 * time.Second

// ──────────────────────────── 全局变量 ────────────────────────────

// errQueueNotRunning 消息队列未运行
var errQueueNotRunning = errors.New("pulsar message queue is not running")

// ──────────────────────────── 导出函数 ────────────────────────────

// NewMessageQueuePulsar 创建 Pulsar 消息队列，不建立连接。
// Python: MessageQueuePulsar.__init__(pulsar_config)
func NewMessageQueuePulsar(cfg *config.PulsarConfig) *MessageQueuePulsar {
	url := ""
	maxWorkers := 8
	if cfg != nil {
		url = cfg.URL
		if cfg.MaxWorkers > 0 {
			maxWorkers = cfg.MaxWorkers
		}
	}
	return &MessageQueuePulsar{
		url:           url,
		maxWorkers:    maxWorkers,
		maxProducers:  MaxProducers,
		startClient:   newSDKClient,
		producers:     make(map[string]*list.Element),
		producerOrder: list.New(),
		subs:          make(map[string]*PulsarSubscription),
	}
}

// Start 启动消息队列。
// Python: MessageQueuePulsar.start() L101-107
// Go 侧 start 无返回值（接口约束），建客户端失败时记 Error 日志并保持未运行。
//
// 并发纪律：running 与 client 同锁读写；建客户端（可能阻塞）在锁外做，
// 回到锁内后必须二次检查 running，避免两个 Start 并发时后建的 client 覆盖前者而泄漏。
func (q *MessageQueuePulsar) Start() {
	q.mu.Lock()
	if q.running {
		q.mu.Unlock()
		return
	}
	q.mu.Unlock()

	client, err := q.startClient(q.url)
	if err != nil {
		// T-05d：Start 无返回值，记录最近一次启动错误供调用方感知。
		q.mu.Lock()
		q.lastStartError = err
		q.mu.Unlock()
		logger.Error(logComponent).
			Str("event_type", "mq_pulsar_start_failed").
			Str("url", q.url).
			Err(err).
			Msg("create pulsar client failed")
		return
	}

	q.mu.Lock()
	if q.running {
		// 并发 Start：别的协程已先一步启动，自己建的 client 无人使用，在此关闭
		q.mu.Unlock()
		client.Close()
		return
	}
	q.client = client
	q.running = true
	q.lastStartError = nil
	q.mu.Unlock()

	logger.Info(logComponent).
		Str("event_type", "mq_pulsar_started").
		Str("url", q.url).
		Msg("pulsar message queue started")
}

// LastStartError 返回最近一次 Start 建客户端失败的 error（T-05d）。
// Start 无返回值（接口约束），调用方用它感知启动失败；成功后又清空。
func (q *MessageQueuePulsar) LastStartError() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.lastStartError
}

// Stop 停止消息队列，关闭全部订阅与 producer。
// Python: MessageQueuePulsar.stop() L109-124
//
// 并发纪律：先置 running=false（不接受新的 Produce/Subscribe），等全部在途 Send 结束，
// 再关闭订阅、producer 与 client；全程与 Start 共用 q.mu 保护 client/running。
func (q *MessageQueuePulsar) Stop(ctx context.Context) error {
	q.mu.Lock()
	if !q.running {
		q.mu.Unlock()
		return nil
	}
	q.running = false
	q.mu.Unlock()

	// 等在途 Send 结束（Python executor.shutdown(wait=True) 语义），
	// 免得 client 关闭时把在途发送断成假失败。
	q.sendWG.Wait()

	q.mu.Lock()
	topics := make([]string, 0, len(q.subs))
	for topic := range q.subs {
		topics = append(topics, topic)
	}
	q.mu.Unlock()

	logger.Info(logComponent).
		Str("event_type", "mq_pulsar_closing_subscriptions").
		Int("subscription_count", len(topics)).
		Msg("closing subscriptions")
	for _, topic := range topics {
		if err := q.Unsubscribe(ctx, topic); err != nil {
			logger.Warn(logComponent).
				Str("event_type", "mq_pulsar_unsubscribe_failed").
				Str("topic", topic).
				Err(err).
				Msg("unsubscribe failed during stop")
		}
	}

	q.mu.Lock()
	producerCount := q.producerOrder.Len()
	logger.Info(logComponent).
		Str("event_type", "mq_pulsar_closing_producers").
		Int("producer_count", producerCount).
		Msg("closing producers")
	for elem := q.producerOrder.Front(); elem != nil; elem = elem.Next() {
		elem.Value.(*producerEntry).producer.Close()
	}
	q.producers = make(map[string]*list.Element)
	q.producerOrder.Init()
	client := q.client
	q.client = nil
	q.mu.Unlock()

	if client != nil {
		client.Close()
	}

	logger.Info(logComponent).
		Str("event_type", "mq_pulsar_stopped").
		Msg("pulsar message queue stopped")
	return nil
}

// Subscribe 创建 topic 订阅。
// Python: MessageQueuePulsar.subscribe(topic) L126-139
// Python 用 try/except 包住全部步骤（含 _validate_running），统一转成订阅错误。
//
// 并发纪律：查表与建 consumer 在同一临界区（持 q.mu）完成，杜绝「先查后建」竞态
// 导致同 topic 建出两个 consumer（后写覆盖、先建的泄漏）。
// 代价是 Subscribe 期间阻塞同队列的其它锁操作（建订阅相对低频，可接受）。
func (q *MessageQueuePulsar) Subscribe(topic string) (message_queue.SubscriptionBase, error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if !q.running || q.client == nil {
		return nil, exception.BuildError(
			exception.StatusMessageQueueTopicSubscriptionError,
			exception.WithCause(errQueueNotRunning),
			exception.WithParam("topic", topic),
			exception.WithParam("reason", errQueueNotRunning),
		)
	}
	if sub, ok := q.subs[topic]; ok {
		return sub, nil
	}

	consumer, err := q.client.Subscribe(topic, DefaultSubscriptionName)
	if err != nil {
		return nil, exception.BuildError(
			exception.StatusMessageQueueTopicSubscriptionError,
			exception.WithCause(err),
			exception.WithParam("topic", topic),
			exception.WithParam("reason", err),
		)
	}

	sub := newPulsarSubscription(topic, consumer)
	q.subs[topic] = sub

	logger.Info(logComponent).
		Str("event_type", "mq_pulsar_subscription_created").
		Str("topic", topic).
		Msg("create new subscription")
	return sub, nil
}

// IsRunning 返回队列是否处于运行态（诊断与测试用）。
func (q *MessageQueuePulsar) isRunning() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.running
}

// Unsubscribe 取消 topic 订阅。
// Python: MessageQueuePulsar.unsubscribe(topic) L141-145
// 不存在的 topic 返回 nil（对齐 Python pop(topic, None) 后空判）。
//
// ctx 语义：Deactivate 内部同步等消费 goroutine 退出（上限 deactivateWaitTimeout），
// 这里用 ctx 兜一层 —— 调用方给 Stop 的期限到了就立即返回，不再等满 5 秒。
func (q *MessageQueuePulsar) Unsubscribe(ctx context.Context, topic string) error {
	q.mu.Lock()
	sub, ok := q.subs[topic]
	if ok {
		delete(q.subs, topic)
	}
	q.mu.Unlock()

	if !ok {
		return nil
	}

	// Deactivate 是同步阻塞的（接口无 ctx），放到协程里等，受调用方 ctx 约束。
	done := make(chan struct{})
	go func() {
		sub.Deactivate()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		logger.Warn(logComponent).
			Str("event_type", "mq_pulsar_unsubscribe_timeout").
			Str("topic", topic).
			Err(ctx.Err()).
			Msg("unsubscribe context expired, abandoning wait")
	}

	logger.Info(logComponent).
		Str("event_type", "mq_pulsar_unsubscribed").
		Str("topic", topic).
		Msg("unsubscribed")
	return nil
}

// Produce 发布消息到指定 topic。
// Python: MessageQueuePulsar.produce_message(topic, message) L151-177
// Python 用 try/except 包住全部步骤（含 _validate_running），统一转成生产错误。
func (q *MessageQueuePulsar) Produce(ctx context.Context, topic string, msg message_queue.QueueMessageBase) error {
	if err := q.produceMessage(ctx, topic, msg); err != nil {
		if baseErr, ok := err.(*exception.BaseError); ok {
			// 透传 BaseError 时补 topic（T-05a）：生产错误日志依赖 params["topic"]
			// 定位消息去向；内层错误（如序列化失败）可能没带 topic。
			if params := baseErr.Params(); params != nil {
				if _, has := params["topic"]; !has {
					params["topic"] = topic
				}
			}
			return err
		}
		return exception.BuildError(
			exception.StatusMessageQueueTopicMessageProductionError,
			exception.WithCause(err),
			exception.WithParam("topic", topic),
			exception.WithParam("message", msg),
			exception.WithParam("reason", err),
		)
	}
	return nil
}

// SetMessageHandler 设置消息处理回调。实现 SubscriptionBase 接口。
func (s *PulsarSubscription) SetMessageHandler(handler func(ctx context.Context, payload map[string]any) (any, error)) {
	s.handlerMu.Lock()
	defer s.handlerMu.Unlock()
	s.handler = handler
}

// Activate 激活订阅，启动消费 goroutine（幂等）。
// Python: PulsarSubscription.activate() L35-39
func (s *PulsarSubscription) Activate() {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()

	if s.active.Load() {
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.done = make(chan struct{})
	s.active.Store(true)

	go s.consumeLoop(ctx)

	logger.Info(logComponent).
		Str("event_type", "mq_pulsar_subscription_activated").
		Str("topic", s.topic).
		Msg("pulsar subscription activated")
}

// Deactivate 停用订阅，同步等待消费 goroutine 退出（幂等）。
// Python: PulsarSubscription.deactivate() L41-59
// Go 接口无 ctx/error 返回（偏差 D3），改为同步阻塞，最长等待一个 receive 超时周期。
//
// 关键：必须无条件关闭 consumer。订阅可能从未 Activate（active=false），
// 但 Subscribe 已经建了 consumer —— 若此时直接 return，SDK 层 consumer 永不关闭
// （Python 靠 pulsar 客户端的 close 连带回收，Go 的窄接口只关连接池，兜不住）。
// 另外 <-done 不能无限等：handler 可能卡在不可取消的外部 IO，等不见底就让
// Unsubscribe/Stop 永久阻塞（Python 用 asyncio.wait_for 超时后继续）。
func (s *PulsarSubscription) Deactivate() {
	s.stateMu.Lock()
	wasActive := s.active.Load()
	s.active.Store(false)
	cancel := s.cancel
	done := s.done
	s.stateMu.Unlock()

	if cancel != nil {
		cancel()
	}
	// 关闭消费者以解除阻塞中的 Receive（无论是否曾激活）
	s.consumer.Close()

	// 只有激活过才有消费 goroutine；未激活时 done 永不关闭，不能等。
	if wasActive && done != nil {
		select {
		case <-done:
		case <-time.After(deactivateWaitTimeout):
			logger.Warn(logComponent).
				Str("event_type", "mq_pulsar_deactivate_timeout").
				Str("topic", s.topic).
				Float64("timeout_sec", deactivateWaitTimeout.Seconds()).
				Msg("timed out waiting for consume goroutine to exit, abandoning wait")
		}
	}

	logger.Info(logComponent).
		Str("event_type", "mq_pulsar_subscription_deactivated").
		Str("topic", s.topic).
		Msg("pulsar subscription deactivated")
}

// IsActive 返回订阅是否活跃。实现 SubscriptionBase 接口。
func (s *PulsarSubscription) IsActive() bool { return s.active.Load() }

// ──────────────────────────── 非导出函数 ────────────────────────────

// newPulsarSubscription 创建订阅。
func newPulsarSubscription(topic string, consumer pulsarConsumerAPI) *PulsarSubscription {
	return &PulsarSubscription{
		topic:    topic,
		consumer: consumer,
		done:     make(chan struct{}),
	}
}

// nextReceiveBackoff 计算下一次 Receive 错误退避（T-03）：100ms 起步，
// 每轮翻倍封顶 5s。当前值为 0 表示首次错误。
func nextReceiveBackoff(current time.Duration) time.Duration {
	if current <= 0 {
		return receiveErrorBackoffMin
	}
	next := current * 2
	if next > receiveErrorBackoffMax {
		return receiveErrorBackoffMax
	}
	return next
}

// sleepWithBackoff 按退避时长等待；ctx 取消时提前返回 false。
func sleepWithBackoff(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// consumeLoop 消费循环主逻辑。
// Python: PulsarSubscription._consume_loop() L64-83
func (s *PulsarSubscription) consumeLoop(ctx context.Context) {
	defer close(s.done)

	// T-03：非超时 Receive 错误（如 ConsumerClosed）加指数退避，避免热循环
	// 100% CPU 日志风暴；成功 Receive 后复位。
	var errBackoff time.Duration
	for s.active.Load() {
		recvCtx, cancel := context.WithTimeout(ctx, receiveTimeout)
		msg, err := s.consumer.Receive(recvCtx)
		cancel()

		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				// 对齐 pulsar.Timeout: continue
				continue
			}
			if ctx.Err() != nil {
				return
			}
			logger.Error(logComponent).
				Str("event_type", "mq_pulsar_receive_error").
				Str("topic", s.topic).
				Err(err).
				Msg("pulsar receive failed")
			errBackoff = nextReceiveBackoff(errBackoff)
			if !sleepWithBackoff(ctx, errBackoff) || !s.active.Load() {
				return
			}
			continue
		}
		errBackoff = 0

		decoded, err := dmessage_queue.DeserializeMessage(msg.Payload())
		if err != nil {
			logger.Error(logComponent).
				Str("event_type", "mq_pulsar_deserialize_error").
				Str("topic", s.topic).
				Err(err).
				Msg("pulsar message deserialize failed")
			s.nack(msg)
			continue
		}

		payload, err := dmessage_queue.MessageToMap(decoded)
		if err != nil {
			logger.Error(logComponent).
				Str("event_type", "mq_pulsar_message_to_map_error").
				Str("topic", s.topic).
				Err(err).
				Msg("pulsar message to map failed")
			s.nack(msg)
			continue
		}

		logger.Info(logComponent).
			Str("event_type", "mq_pulsar_message_received").
			Str("topic", s.topic).
			Str("message_id", decoded.GetMessageID()).
			Str("message_class", fmt.Sprint(payload["__class__"])).
			Str("message_type", fmt.Sprint(payload["type"])).
			Msg("received message")

		if err := s.callHandler(ctx, payload); err != nil {
			logger.Error(logComponent).
				Str("event_type", "mq_pulsar_handler_error").
				Str("topic", s.topic).
				Err(err).
				Msg("pulsar message handler failed")
			// 对齐 Python 异常路径：不 acknowledge；T-02 起显式 Nack 触发重投/DLQ。
			s.nack(msg)
			continue
		}

		if err := s.consumer.Ack(msg); err != nil {
			logger.Error(logComponent).
				Str("event_type", "mq_pulsar_ack_error").
				Str("topic", s.topic).
				Err(err).
				Msg("pulsar message ack failed")
		}
	}
}

// nack 否定确认消息（触发重投 / 进 DLQ，T-02）。
// Nack 失败仅记录错误，不阻塞消费循环。
func (s *PulsarSubscription) nack(msg pulsarMessageAPI) {
	if err := s.consumer.Nack(msg); err != nil {
		logger.Error(logComponent).
			Str("event_type", "mq_pulsar_nack_error").
			Str("topic", s.topic).
			Err(err).
			Msg("pulsar message nack failed")
	}
}

// callHandler 调用已注册的处理器；未注册时返回 nil。
// Python: if self._handler: await self._handler(payload)
//
// handler 是外部注入的业务回调，panic 会直接终止整个进程（Go goroutine panic
// 没有边界，不是丢一条消息）。此处逐条 recover：命中记 Error（带 message_id
// 与 panic 值）并返回错误，调用方据此走「不 ack」分支（消息重投），然后继续
// 消费下一条 —— 对齐 Python 的 except Exception 包住 handler 调用。
func (s *PulsarSubscription) callHandler(ctx context.Context, payload map[string]any) (err error) {
	s.handlerMu.RLock()
	handler := s.handler
	s.handlerMu.RUnlock()

	if handler == nil {
		return nil
	}
	defer func() {
		if r := recover(); r != nil {
			logger.Error(logComponent).
				Str("event_type", "mq_pulsar_handler_panic").
				Str("topic", s.topic).
				Str("message_id", fmt.Sprint(payload["message_id"])).
				Str("panic", fmt.Sprint(r)).
				Msg("pulsar message handler panicked")
			err = fmt.Errorf("handler panic: %v", r)
		}
	}()
	_, err = handler(ctx, payload)
	return err
}

// produceMessage 发布消息的内部实现。
//
// 并发纪律：入口判 running 与真正使用 client 必须能在同一把锁下闭环 ——
// 这里的 running 检查只是快速失败，真正保证「不拿 nil client」的是
// getOrCreateProducer 里在 q.mu 内的二次判空（见该方法注释）。
// 进入 Send 前 sendWG.Add(1)，Stop 在关闭 client 前 wait 它（Python executor 排空语义）。
func (q *MessageQueuePulsar) produceMessage(ctx context.Context, topic string, msg message_queue.QueueMessageBase) error {
	q.mu.Lock()
	if !q.running {
		q.mu.Unlock()
		return errQueueNotRunning
	}
	// 与 Stop 的「置 running=false → sendWG.Wait()」配对：在锁内 Add 保证
	// Stop 开始等待后不会有新的 Send 漏进来。
	q.sendWG.Add(1)
	q.mu.Unlock()
	defer q.sendWG.Done()

	producer, err := q.getOrCreateProducer(topic)
	if err != nil {
		return err
	}

	content, err := dmessage_queue.SerializeMessage(msg)
	if err != nil {
		return err
	}

	logger.Info(logComponent).
		Str("event_type", "mq_pulsar_sending").
		Str("topic", topic).
		Str("message_id", msg.GetMessageID()).
		Msg("sending message")

	if err := producer.Send(ctx, content, msg.GetMessageID()); err != nil {
		return err
	}

	logger.Info(logComponent).
		Str("event_type", "mq_pulsar_sent").
		Str("topic", topic).
		Str("message_id", msg.GetMessageID()).
		Msg("message sent successfully")
	return nil
}

// getOrCreateProducer 获取或创建 topic 对应的 producer，带 LRU 淘汰。
// Python: MessageQueuePulsar._get_or_create_producer(topic) L179-208
// 单锁内完成全部判断与创建（偏差 D2：取消 Python 的双检快路径，
// 因其无锁读 map 在 Go 属数据竞争）。
//
// 锁内必须重新判 client != nil：进入本函数前 running 检查可能通过，但随后
// Stop 已在本锁内把 client 置 nil（running 同时翻 false）。不做二次判空会
// 拿 nil 调 CreateProducer 直接 panic（S-07）。
func (q *MessageQueuePulsar) getOrCreateProducer(topic string) (pulsarProducerAPI, error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.client == nil {
		return nil, errQueueNotRunning
	}

	if elem, ok := q.producers[topic]; ok {
		q.producerOrder.MoveToBack(elem)
		return elem.Value.(*producerEntry).producer, nil
	}

	if len(q.producers) >= q.maxProducers {
		if front := q.producerOrder.Front(); front != nil {
			evicted := front.Value.(*producerEntry)
			q.producerOrder.Remove(front)
			delete(q.producers, evicted.topic)
			evicted.producer.Close()
			logger.Debug(logComponent).
				Str("event_type", "mq_pulsar_producer_evicted").
				Str("topic", evicted.topic).
				Msg("LRU producer evicted")
		}
	}

	logger.Info(logComponent).
		Str("event_type", "mq_pulsar_producer_creating").
		Str("topic", topic).
		Msg("creating new producer")

	producer, err := q.client.CreateProducer(topic)
	if err != nil {
		return nil, err
	}
	q.producers[topic] = q.producerOrder.PushBack(&producerEntry{topic: topic, producer: producer})
	return producer, nil
}
