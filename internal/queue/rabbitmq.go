package queue

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sync"

	amqp "github.com/rabbitmq/amqp091-go"
)

// RabbitMQClient wraps an AMQP 0-9-1 connection and manages durable queue publishing and consuming.
type RabbitMQClient struct {
	conn      *amqp.Connection
	pubCh     *amqp.Channel
	pubMu     sync.Mutex
	queueName string
}

// NewRabbitMQClient dials RabbitMQ and declares a durable queue so messages survive broker restarts.
func NewRabbitMQClient(url, queueName string) (*RabbitMQClient, error) {
	conn, err := amqp.Dial(url)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to RabbitMQ: %w", err)
	}

	ch, err := conn.Channel()
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("failed to open RabbitMQ channel: %w", err)
	}

	// Declare a durable queue (durable=true) so queued messages are persisted to disk.
	if _, err := declareDurableQueue(ch, queueName); err != nil {
		ch.Close()
		conn.Close()
		return nil, err
	}

	log.Printf("Connected to RabbitMQ successfully (queue: %s)", queueName)

	return &RabbitMQClient{
		conn:      conn,
		pubCh:     ch,
		queueName: queueName,
	}, nil
}

func declareDurableQueue(ch *amqp.Channel, queueName string) (amqp.Queue, error) {
	q, err := ch.QueueDeclare(
		queueName, // name
		true,      // durable: survive broker restart
		false,     // delete when unused
		false,     // exclusive
		false,     // no-wait
		nil,       // arguments
	)
	if err != nil {
		return amqp.Queue{}, fmt.Errorf("failed to declare queue %q: %w", queueName, err)
	}
	return q, nil
}

// PublishTaskEvent serializes a TaskEvent to JSON and pushes it to the durable RabbitMQ queue.
func (r *RabbitMQClient) PublishTaskEvent(ctx context.Context, event TaskEvent) error {
	body, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("failed to marshal task event: %w", err)
	}

	r.pubMu.Lock()
	defer r.pubMu.Unlock()

	if r.pubCh == nil || r.pubCh.IsClosed() {
		ch, err := r.conn.Channel()
		if err != nil {
			return fmt.Errorf("failed to reopen publish channel: %w", err)
		}
		if _, err := declareDurableQueue(ch, r.queueName); err != nil {
			ch.Close()
			return err
		}
		r.pubCh = ch
	}

	err = r.pubCh.PublishWithContext(
		ctx,
		"",          // default exchange routes directly to the queue by routing key
		r.queueName, // routing key = queue name
		false,       // mandatory
		false,       // immediate
		amqp.Publishing{
			ContentType:  "application/json",
			DeliveryMode: amqp.Persistent, // persist message to disk
			MessageId:    event.EventID.String(),
			Type:         string(event.EventType),
			Body:         body,
		},
	)
	if err != nil {
		return fmt.Errorf("failed to publish task event: %w", err)
	}

	return nil
}

// ConsumeTaskEvents starts consuming messages from the queue using manual acknowledgments.
// It blocks until ctx is canceled or the broker closes the delivery channel.
func (r *RabbitMQClient) ConsumeTaskEvents(ctx context.Context, handler func(context.Context, TaskEvent) error) error {
	ch, err := r.conn.Channel()
	if err != nil {
		return fmt.Errorf("failed to open consumer channel: %w", err)
	}
	defer ch.Close()

	if _, err := declareDurableQueue(ch, r.queueName); err != nil {
		return err
	}

	// Fair dispatch: deliver only 1 unacknowledged message at a time to this worker.
	if err := ch.Qos(1, 0, false); err != nil {
		return fmt.Errorf("failed to set QoS: %w", err)
	}

	msgs, err := ch.Consume(
		r.queueName, // queue
		"",          // consumer tag (auto-generated)
		false,       // autoAck=false: worker explicitly Acks after processing
		false,       // exclusive
		false,       // noLocal
		false,       // noWait
		nil,         // args
	)
	if err != nil {
		return fmt.Errorf("failed to register consumer: %w", err)
	}

	log.Printf("Worker listening for events on queue %q...", r.queueName)

	for {
		select {
		case <-ctx.Done():
			log.Println("Consumer shutting down gracefully...")
			return nil
		case msg, ok := <-msgs:
			if !ok {
				return fmt.Errorf("rabbitmq delivery channel closed")
			}

			var event TaskEvent
			if err := json.Unmarshal(msg.Body, &event); err != nil {
				log.Printf("QUEUE ERROR: malformed event JSON (discarding): %v", err)
				// Do not requeue malformed messages to avoid an infinite poison-pill loop.
				_ = msg.Nack(false, false)
				continue
			}

			if err := handler(ctx, event); err != nil {
				log.Printf("QUEUE ERROR: failed to handle event %s (%s), requeuing: %v", event.EventID, event.EventType, err)
				_ = msg.Nack(false, true)
				continue
			}

			if err := msg.Ack(false); err != nil {
				log.Printf("QUEUE WARNING: failed to ack event %s: %v", event.EventID, err)
			}
		}
	}
}

// Close gracefully closes the RabbitMQ channel and connection.
func (r *RabbitMQClient) Close() error {
	if r == nil {
		return nil
	}

	r.pubMu.Lock()
	if r.pubCh != nil && !r.pubCh.IsClosed() {
		_ = r.pubCh.Close()
	}
	r.pubMu.Unlock()

	if r.conn != nil && !r.conn.IsClosed() {
		if err := r.conn.Close(); err != nil {
			return fmt.Errorf("error closing RabbitMQ connection: %w", err)
		}
		log.Println("RabbitMQ connection closed.")
	}
	return nil
}
