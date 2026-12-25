package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/blockaryan/taskflow/internal/config"
)

const (
	retryCountHeader = "x-retry-count"
	lastErrorHeader  = "x-last-error"
)

var errMalformedPayload = errors.New("malformed event payload")

type queueBinding struct {
	name       string
	bindingKey string
}

// RabbitMQClient wraps an AMQP 0-9-1 connection and manages topic exchange publishing,
// dead-letter queues (DLQ), exponential backoff delay queues, and manual-ack consumers.
type RabbitMQClient struct {
	url          string
	conn         *amqp.Connection
	pubCh        *amqp.Channel
	pubMu        sync.Mutex
	exchangeName string
	taskQueue    string
	userQueue    string
	maxRetries   int
}

// NewRabbitMQClient dials RabbitMQ and declares the topic exchange, main queues, delay queues, and DLQs.
func NewRabbitMQClient(cfg config.RabbitMQConfig) (*RabbitMQClient, error) {
	conn, err := amqp.Dial(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to RabbitMQ: %w", err)
	}

	ch, err := conn.Channel()
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("failed to open RabbitMQ channel: %w", err)
	}

	maxRetries := cfg.MaxRetries
	if maxRetries < 0 {
		maxRetries = 0
	}

	client := &RabbitMQClient{
		url:          cfg.URL,
		conn:         conn,
		pubCh:        ch,
		exchangeName: cfg.ExchangeName,
		taskQueue:    cfg.TaskQueueName,
		userQueue:    cfg.UserQueueName,
		maxRetries:   maxRetries,
	}

	if err := client.setupTopology(ch); err != nil {
		ch.Close()
		conn.Close()
		return nil, err
	}

	log.Printf("Connected to RabbitMQ successfully (exchange: %s, task_queue: %s, user_queue: %s, max_retries: %d)",
		client.exchangeName, client.taskQueue, client.userQueue, client.maxRetries)

	return client, nil
}

func (r *RabbitMQClient) setupTopology(ch *amqp.Channel) error {
	if err := ch.ExchangeDeclare(
		r.exchangeName,
		"topic",
		true,
		false,
		false,
		false,
		nil,
	); err != nil {
		return fmt.Errorf("failed to declare exchange %q: %w", r.exchangeName, err)
	}

	bindings := []queueBinding{
		{name: r.taskQueue, bindingKey: "task.#"},
		{name: r.userQueue, bindingKey: "user.#"},
	}

	for _, b := range bindings {
		if err := r.declareQueueWithDLQ(ch, b.name, b.bindingKey); err != nil {
			return err
		}
	}

	return nil
}

func (r *RabbitMQClient) declareQueueWithDLQ(ch *amqp.Channel, queueName, bindingKey string) error {
	dlxName := queueName + ".dlx"
	dlqName := queueName + ".dlq"

	// 1. Dead-Letter Exchange & Queue
	if err := ch.ExchangeDeclare(dlxName, "direct", true, false, false, false, nil); err != nil {
		return fmt.Errorf("failed to declare DLX %q: %w", dlxName, err)
	}
	if _, err := ch.QueueDeclare(dlqName, true, false, false, false, nil); err != nil {
		return fmt.Errorf("failed to declare DLQ %q: %w", dlqName, err)
	}
	if err := ch.QueueBind(dlqName, queueName, dlxName, false, nil); err != nil {
		return fmt.Errorf("failed to bind DLQ %q to %q: %w", dlqName, dlxName, err)
	}

	// 2. Main durable queue wired to DLX on Nack(requeue=false)
	mainArgs := amqp.Table{
		"x-dead-letter-exchange":    dlxName,
		"x-dead-letter-routing-key": queueName,
	}
	if _, err := ch.QueueDeclare(queueName, true, false, false, false, mainArgs); err != nil {
		return fmt.Errorf("failed to declare queue %q: %w", queueName, err)
	}
	if err := ch.QueueBind(queueName, bindingKey, r.exchangeName, false, nil); err != nil {
		return fmt.Errorf("failed to bind queue %q to %q (%s): %w", queueName, r.exchangeName, bindingKey, err)
	}

	// 3. Per-attempt TTL + DLX delay queues for non-blocking exponential backoff retries
	for attempt := 1; attempt <= r.maxRetries; attempt++ {
		delayQueue := RetryQueueName(queueName, attempt)
		delayArgs := amqp.Table{
			"x-message-ttl":             int32(retryDelayMillis(attempt)),
			"x-dead-letter-exchange":    "",
			"x-dead-letter-routing-key": queueName,
		}
		if _, err := ch.QueueDeclare(delayQueue, true, false, false, false, delayArgs); err != nil {
			return fmt.Errorf("failed to declare retry delay queue %q: %w", delayQueue, err)
		}
	}

	return nil
}

// RetryQueueName returns the delay queue name for a specific retry attempt.
func RetryQueueName(queueName string, attempt int) string {
	return fmt.Sprintf("%s.retry.%d", queueName, attempt)
}

func retryDelayMillis(attempt int) int {
	switch attempt {
	case 1:
		return 5000 // 5s
	case 2:
		return 15000 // 15s
	case 3:
		return 30000 // 30s
	default:
		return 60000 // 60s
	}
}

// PublishTaskEvent serializes a TaskEvent to JSON and publishes it to the topic exchange.
func (r *RabbitMQClient) PublishTaskEvent(ctx context.Context, event TaskEvent) error {
	return r.publishJSON(ctx, r.exchangeName, string(event.EventType), event.EventID.String(), string(event.EventType), event, nil)
}

// PublishUserEvent serializes a UserEvent to JSON and publishes it to the topic exchange.
func (r *RabbitMQClient) PublishUserEvent(ctx context.Context, event UserEvent) error {
	return r.publishJSON(ctx, r.exchangeName, string(event.EventType), event.EventID.String(), string(event.EventType), event, nil)
}

func (r *RabbitMQClient) publishJSON(
	ctx context.Context,
	exchange, routingKey, messageID, msgType string,
	payload any,
	headers amqp.Table,
) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("failed to marshal event: %w", err)
	}
	return r.publishRaw(ctx, exchange, routingKey, messageID, msgType, body, headers)
}

func (r *RabbitMQClient) publishRaw(
	ctx context.Context,
	exchange, routingKey, messageID, msgType string,
	body []byte,
	headers amqp.Table,
) error {
	r.pubMu.Lock()
	defer r.pubMu.Unlock()

	if err := r.ensurePublishChannelLocked(); err != nil {
		return err
	}

	if err := r.pubCh.PublishWithContext(
		ctx,
		exchange,
		routingKey,
		false,
		false,
		amqp.Publishing{
			ContentType:  "application/json",
			DeliveryMode: amqp.Persistent,
			MessageId:    messageID,
			Type:         msgType,
			Headers:      headers,
			Body:         body,
		},
	); err != nil {
		return fmt.Errorf("failed to publish event: %w", err)
	}

	return nil
}

func (r *RabbitMQClient) ensurePublishChannelLocked() error {
	if r.conn == nil || r.conn.IsClosed() {
		conn, err := amqp.Dial(r.url)
		if err != nil {
			return fmt.Errorf("failed to reconnect to RabbitMQ: %w", err)
		}
		r.conn = conn
		r.pubCh = nil
		log.Println("Reconnected to RabbitMQ successfully.")
	}

	if r.pubCh == nil || r.pubCh.IsClosed() {
		ch, err := r.conn.Channel()
		if err != nil {
			return fmt.Errorf("failed to reopen publish channel: %w", err)
		}
		if err := r.setupTopology(ch); err != nil {
			_ = ch.Close()
			return err
		}
		r.pubCh = ch
	}

	return nil
}

// ConsumeTaskEvents consumes task lifecycle events with manual Ack, delay-queue retries, and DLQ routing.
func (r *RabbitMQClient) ConsumeTaskEvents(ctx context.Context, handler func(context.Context, TaskEvent) error) error {
	return r.consumeQueue(ctx, r.taskQueue, func(ctx context.Context, body []byte) error {
		var event TaskEvent
		if err := json.Unmarshal(body, &event); err != nil {
			return fmt.Errorf("%w: %v", errMalformedPayload, err)
		}
		return handler(ctx, event)
	})
}

// ConsumeUserEvents consumes user lifecycle events with manual Ack, delay-queue retries, and DLQ routing.
func (r *RabbitMQClient) ConsumeUserEvents(ctx context.Context, handler func(context.Context, UserEvent) error) error {
	return r.consumeQueue(ctx, r.userQueue, func(ctx context.Context, body []byte) error {
		var event UserEvent
		if err := json.Unmarshal(body, &event); err != nil {
			return fmt.Errorf("%w: %v", errMalformedPayload, err)
		}
		return handler(ctx, event)
	})
}

func (r *RabbitMQClient) consumeQueue(ctx context.Context, queueName string, handler func(context.Context, []byte) error) error {
	ch, err := r.conn.Channel()
	if err != nil {
		return fmt.Errorf("failed to open consumer channel: %w", err)
	}
	defer ch.Close()

	if err := r.setupTopology(ch); err != nil {
		return err
	}

	if err := ch.Qos(1, 0, false); err != nil {
		return fmt.Errorf("failed to set QoS: %w", err)
	}

	msgs, err := ch.Consume(queueName, "", false, false, false, false, nil)
	if err != nil {
		return fmt.Errorf("failed to register consumer for %q: %w", queueName, err)
	}

	log.Printf("Worker listening on queue %q (dlq: %s.dlq)...", queueName, queueName)

	republish := func(pubCtx context.Context, targetQueue string, body []byte, msgID, msgType string, headers amqp.Table) error {
		return r.publishRaw(pubCtx, "", targetQueue, msgID, msgType, body, headers)
	}

	for {
		select {
		case <-ctx.Done():
			log.Printf("Consumer for %q shutting down gracefully...", queueName)
			return nil
		case msg, ok := <-msgs:
			if !ok {
				return fmt.Errorf("rabbitmq delivery channel closed for queue %q", queueName)
			}
			ProcessDelivery(ctx, queueName, msg, r.maxRetries, handler, republish)
		}
	}
}

// ProcessDelivery executes a message handler, records Prometheus metrics, and handles Ack,
// delay-queue retry republishing, or DLQ routing.
func ProcessDelivery(
	ctx context.Context,
	queueName string,
	msg amqp.Delivery,
	maxRetries int,
	handler func(context.Context, []byte) error,
	republish func(ctx context.Context, targetQueue string, body []byte, msgID, msgType string, headers amqp.Table) error,
) {
	eventType := msg.Type
	if eventType == "" {
		eventType = "unknown"
	}

	start := time.Now()
	err := handler(ctx, msg.Body)
	WorkerEventDurationSeconds.WithLabelValues(eventType).Observe(time.Since(start).Seconds())

	if err == nil {
		if ackErr := msg.Ack(false); ackErr != nil {
			log.Printf("QUEUE WARNING: failed to ack message %s on %q: %v", msg.MessageId, queueName, ackErr)
		}
		WorkerEventsProcessedTotal.WithLabelValues(eventType, "ack").Inc()
		return
	}

	if errors.Is(err, errMalformedPayload) {
		log.Printf("QUEUE ERROR: malformed JSON on %q (routing to %s.dlq): %v", queueName, queueName, err)
		_ = msg.Nack(false, false)
		WorkerEventsProcessedTotal.WithLabelValues(eventType, "dlq").Inc()
		return
	}

	retries := GetRetryCount(msg.Headers)
	if retries < maxRetries && republish != nil {
		nextAttempt := retries + 1
		delayQueue := RetryQueueName(queueName, nextAttempt)

		nextHeaders := cloneHeaders(msg.Headers)
		nextHeaders[retryCountHeader] = int32(nextAttempt)
		nextHeaders[lastErrorHeader] = err.Error()

		if pubErr := republish(ctx, delayQueue, msg.Body, msg.MessageId, msg.Type, nextHeaders); pubErr != nil {
			log.Printf("QUEUE WARNING: delay republish to %q failed (requeueing): %v", delayQueue, pubErr)
			_ = msg.Nack(false, true)
			return
		}

		log.Printf("QUEUE RETRY: message %s on %q scheduled on %q (attempt %d/%d): %v",
			msg.MessageId, queueName, delayQueue, nextAttempt, maxRetries, err)
		_ = msg.Ack(false)
		WorkerEventsProcessedTotal.WithLabelValues(eventType, "retry").Inc()
		return
	}

	log.Printf("QUEUE DLQ: message %s on %q exhausted %d retries (routing to %s.dlq): %v",
		msg.MessageId, queueName, retries, queueName, err)
	_ = msg.Nack(false, false)
	WorkerEventsProcessedTotal.WithLabelValues(eventType, "dlq").Inc()
}

// GetRetryCount extracts the integer retry counter from AMQP message headers.
func GetRetryCount(headers amqp.Table) int {
	if headers == nil {
		return 0
	}
	raw, ok := headers[retryCountHeader]
	if !ok || raw == nil {
		return 0
	}
	switch v := raw.(type) {
	case int:
		return v
	case int32:
		return int(v)
	case int64:
		return int(v)
	default:
		return 0
	}
}

func cloneHeaders(src amqp.Table) amqp.Table {
	dst := make(amqp.Table, len(src)+2)
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// Close gracefully closes the RabbitMQ channel and connection.
func (r *RabbitMQClient) Close() error {
	if r == nil {
		return nil
	}

	r.pubMu.Lock()
	defer r.pubMu.Unlock()

	if r.pubCh != nil && !r.pubCh.IsClosed() {
		_ = r.pubCh.Close()
	}

	if r.conn != nil && !r.conn.IsClosed() {
		if err := r.conn.Close(); err != nil {
			return fmt.Errorf("error closing RabbitMQ connection: %w", err)
		}
		log.Println("RabbitMQ connection closed.")
	}
	return nil
}
