package worker

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"devflow/internal/metrics"
	"devflow/internal/mq"
	"devflow/internal/service"

	amqp "github.com/rabbitmq/amqp091-go"
)

type stubAcknowledger struct {
	ackCount int
	ackErr   error
}

func (a *stubAcknowledger) Ack(uint64, bool) error {
	a.ackCount++
	return a.ackErr
}

func (a *stubAcknowledger) Nack(uint64, bool, bool) error { return nil }
func (a *stubAcknowledger) Reject(uint64, bool) error     { return nil }

type stubRecoveryBroker struct {
	deadLettered int
	retried      int
}

func (b *stubRecoveryBroker) DeadLetter(context.Context, string, amqp.Delivery, string) error {
	b.deadLettered++
	return nil
}

func (b *stubRecoveryBroker) RetryOrDeadLetter(context.Context, string, amqp.Delivery, error) error {
	b.retried++
	return nil
}

type stubNotificationCreator struct {
	created bool
	err     error
}

func (c *stubNotificationCreator) CreateNowWithResult(context.Context, service.CreateNotificationInput) (bool, error) {
	return c.created, c.err
}

type stubFeedDistributor struct {
	err error
}

func (d *stubFeedDistributor) DistributeFeedNow(context.Context, uint64, uint64, time.Time) error {
	return d.err
}

func assertMQConsumeDelta(t *testing.T, queue, result string, want float64, fn func()) {
	t.Helper()
	m := metrics.Default()
	before := m.MQConsumeCount(queue, result)
	fn()
	after := m.MQConsumeCount(queue, result)
	if got := after - before; got != want {
		t.Fatalf("mq_consume_total{queue=%q,result=%q} delta = %v, want %v", queue, result, got, want)
	}
}

func TestHandleNotificationDeliveryMetrics(t *testing.T) {
	ctx := context.Background()
	postID := uint64(10)
	validBody, err := json.Marshal(mq.NotificationEvent{
		EventID: "evt-1",
		UserID:  1,
		ActorID: 2,
		Type:    "like",
		PostID:  &postID,
	})
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}

	t.Run("ok", func(t *testing.T) {
		ack := &stubAcknowledger{}
		broker := &stubRecoveryBroker{}
		creator := &stubNotificationCreator{created: true}
		assertMQConsumeDelta(t, mq.QueueNotificationCreate, metrics.MQResultOK, 1, func() {
			handleNotificationDelivery(ctx, broker, creator, amqp.Delivery{Body: validBody, Acknowledger: ack})
		})
		if ack.ackCount != 1 || broker.deadLettered != 0 || broker.retried != 0 {
			t.Fatalf("unexpected delivery actions: ack=%d dlq=%d retry=%d", ack.ackCount, broker.deadLettered, broker.retried)
		}
	})

	t.Run("duplicate", func(t *testing.T) {
		ack := &stubAcknowledger{}
		broker := &stubRecoveryBroker{}
		creator := &stubNotificationCreator{created: false}
		assertMQConsumeDelta(t, mq.QueueNotificationCreate, metrics.MQResultDuplicate, 1, func() {
			handleNotificationDelivery(ctx, broker, creator, amqp.Delivery{Body: validBody, Acknowledger: ack})
		})
		if ack.ackCount != 1 || broker.deadLettered != 0 || broker.retried != 0 {
			t.Fatalf("unexpected delivery actions: ack=%d dlq=%d retry=%d", ack.ackCount, broker.deadLettered, broker.retried)
		}
	})

	t.Run("invalid json goes to dead letter", func(t *testing.T) {
		broker := &stubRecoveryBroker{}
		assertMQConsumeDelta(t, mq.QueueNotificationCreate, metrics.MQResultError, 1, func() {
			handleNotificationDelivery(ctx, broker, &stubNotificationCreator{}, amqp.Delivery{Body: []byte("{")})
		})
		if broker.deadLettered != 1 {
			t.Fatalf("deadLettered = %d, want 1", broker.deadLettered)
		}
	})

	t.Run("invalid event goes to dead letter", func(t *testing.T) {
		broker := &stubRecoveryBroker{}
		body, _ := json.Marshal(mq.NotificationEvent{UserID: 1, ActorID: 2, Type: "like"})
		assertMQConsumeDelta(t, mq.QueueNotificationCreate, metrics.MQResultError, 1, func() {
			handleNotificationDelivery(ctx, broker, &stubNotificationCreator{}, amqp.Delivery{Body: body})
		})
		if broker.deadLettered != 1 {
			t.Fatalf("deadLettered = %d, want 1", broker.deadLettered)
		}
	})

	t.Run("service error retries or dead letters", func(t *testing.T) {
		broker := &stubRecoveryBroker{}
		creator := &stubNotificationCreator{err: errors.New("mysql timeout")}
		assertMQConsumeDelta(t, mq.QueueNotificationCreate, metrics.MQResultError, 1, func() {
			handleNotificationDelivery(ctx, broker, creator, amqp.Delivery{Body: validBody})
		})
		if broker.retried != 1 {
			t.Fatalf("retried = %d, want 1", broker.retried)
		}
	})

	t.Run("ack error", func(t *testing.T) {
		ack := &stubAcknowledger{ackErr: errors.New("channel closed")}
		broker := &stubRecoveryBroker{}
		creator := &stubNotificationCreator{created: true}
		assertMQConsumeDelta(t, mq.QueueNotificationCreate, metrics.MQResultError, 1, func() {
			handleNotificationDelivery(ctx, broker, creator, amqp.Delivery{Body: validBody, Acknowledger: ack})
		})
	})
}

func TestHandleFeedDeliveryMetrics(t *testing.T) {
	ctx := context.Background()
	validBody, err := json.Marshal(mq.PostPublishedEvent{
		EventID:   "evt-post-1",
		PostID:    100,
		AuthorID:  200,
		CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}

	t.Run("ok", func(t *testing.T) {
		ack := &stubAcknowledger{}
		broker := &stubRecoveryBroker{}
		assertMQConsumeDelta(t, mq.QueueFeedDistribute, metrics.MQResultOK, 1, func() {
			handleFeedDelivery(ctx, broker, &stubFeedDistributor{}, amqp.Delivery{Body: validBody, Acknowledger: ack})
		})
		if ack.ackCount != 1 {
			t.Fatalf("ackCount = %d, want 1", ack.ackCount)
		}
	})

	t.Run("invalid json", func(t *testing.T) {
		broker := &stubRecoveryBroker{}
		assertMQConsumeDelta(t, mq.QueueFeedDistribute, metrics.MQResultError, 1, func() {
			handleFeedDelivery(ctx, broker, &stubFeedDistributor{}, amqp.Delivery{Body: []byte("not-json")})
		})
		if broker.deadLettered != 1 {
			t.Fatalf("deadLettered = %d, want 1", broker.deadLettered)
		}
	})

	t.Run("invalid event", func(t *testing.T) {
		broker := &stubRecoveryBroker{}
		body, _ := json.Marshal(mq.PostPublishedEvent{PostID: 1})
		assertMQConsumeDelta(t, mq.QueueFeedDistribute, metrics.MQResultError, 1, func() {
			handleFeedDelivery(ctx, broker, &stubFeedDistributor{}, amqp.Delivery{Body: body})
		})
		if broker.deadLettered != 1 {
			t.Fatalf("deadLettered = %d, want 1", broker.deadLettered)
		}
	})

	t.Run("distribute error", func(t *testing.T) {
		broker := &stubRecoveryBroker{}
		assertMQConsumeDelta(t, mq.QueueFeedDistribute, metrics.MQResultError, 1, func() {
			handleFeedDelivery(ctx, broker, &stubFeedDistributor{err: errors.New("redis down")}, amqp.Delivery{Body: validBody})
		})
		if broker.retried != 1 {
			t.Fatalf("retried = %d, want 1", broker.retried)
		}
	})

	t.Run("ack error", func(t *testing.T) {
		ack := &stubAcknowledger{ackErr: errors.New("channel closed")}
		broker := &stubRecoveryBroker{}
		assertMQConsumeDelta(t, mq.QueueFeedDistribute, metrics.MQResultError, 1, func() {
			handleFeedDelivery(ctx, broker, &stubFeedDistributor{}, amqp.Delivery{Body: validBody, Acknowledger: ack})
		})
	})
}
