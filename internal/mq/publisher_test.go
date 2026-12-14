package mq

import (
	"context"
	"errors"
	"testing"
	"time"

	"devflow/internal/metrics"
)

type stubJSONPublisher struct {
	err error
}

func (s *stubJSONPublisher) PublishJSON(context.Context, string, any) error {
	return s.err
}

func assertMQPublishDelta(t *testing.T, queue, result string, want float64, fn func()) {
	t.Helper()
	m := metrics.Default()
	before := m.MQPublishCount(queue, result)
	fn()
	after := m.MQPublishCount(queue, result)
	if got := after - before; got != want {
		t.Fatalf("mq_publish_total{queue=%q,result=%q} delta = %v, want %v", queue, result, got, want)
	}
}

func TestPublisherMetrics(t *testing.T) {
	ctx := context.Background()

	var nilPub *Publisher
	assertMQPublishDelta(t, QueueNotificationCreate, metrics.MQResultOK, 0, func() {
		if err := nilPub.PublishNotification(ctx, NotificationEvent{Type: "like"}); err != nil {
			t.Fatalf("nil publisher error = %v", err)
		}
	})

	okPub := &Publisher{broker: &stubJSONPublisher{}}
	assertMQPublishDelta(t, QueueNotificationCreate, metrics.MQResultOK, 1, func() {
		if err := okPub.PublishNotification(ctx, NotificationEvent{Type: "like"}); err != nil {
			t.Fatalf("PublishNotification() error = %v", err)
		}
	})
	assertMQPublishDelta(t, QueueFeedDistribute, metrics.MQResultOK, 1, func() {
		if err := okPub.PublishPostPublished(ctx, PostPublishedEvent{PostID: 1, AuthorID: 2, CreatedAt: time.Now()}); err != nil {
			t.Fatalf("PublishPostPublished() error = %v", err)
		}
	})

	errPub := &Publisher{broker: &stubJSONPublisher{err: errors.New("broker down")}}
	assertMQPublishDelta(t, QueueNotificationCreate, metrics.MQResultError, 1, func() {
		if err := errPub.PublishNotification(ctx, NotificationEvent{Type: "follow"}); err == nil {
			t.Fatal("PublishNotification() error = nil, want error")
		}
	})
	assertMQPublishDelta(t, QueueFeedDistribute, metrics.MQResultError, 1, func() {
		if err := errPub.PublishPostPublished(ctx, PostPublishedEvent{PostID: 1}); err == nil {
			t.Fatal("PublishPostPublished() error = nil, want error")
		}
	})
}

func TestBrokerPingNilReturnsError(t *testing.T) {
	var b *Broker
	if err := b.Ping(context.Background()); err == nil {
		t.Fatal("(*Broker)(nil).Ping() error = nil, want error")
	}
}
