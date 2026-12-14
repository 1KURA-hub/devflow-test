package worker

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"devflow/internal/metrics"
	"devflow/internal/mq"
	"devflow/internal/service"

	amqp "github.com/rabbitmq/amqp091-go"
)

type feedDistributor interface {
	DistributeFeedNow(ctx context.Context, authorID, postID uint64, createdAt time.Time) error
}

func StartFeedConsumer(ctx context.Context, broker *mq.Broker, posts *service.PostService) error {
	if broker == nil {
		return nil
	}
	deliveries, err := broker.Consume(mq.QueueFeedDistribute, "devflow-feed-worker")
	if err != nil {
		return err
	}

	go func() {
		backoff := 500 * time.Millisecond
		for {
			select {
			case <-ctx.Done():
				return
			case delivery, ok := <-deliveries:
				if !ok {
					if ctx.Err() != nil {
						return
					}
					log.Printf("feed worker delivery channel closed, waiting to resubscribe")
					var err error
					deliveries, backoff, err = resubscribeConsumer(ctx, broker, mq.QueueFeedDistribute, "devflow-feed-worker", backoff)
					if err != nil {
						return
					}
					continue
				}
				backoff = 500 * time.Millisecond
				handleFeedDelivery(ctx, broker, posts, delivery)
			}
		}
	}()
	return nil
}

func resubscribeConsumer(ctx context.Context, broker *mq.Broker, queueName, consumerName string, backoff time.Duration) (<-chan amqp.Delivery, time.Duration, error) {
	const maxBackoff = 2 * time.Second
	for {
		if err := broker.WaitConnected(ctx); err != nil {
			return nil, backoff, err
		}
		deliveries, err := broker.Consume(queueName, consumerName)
		if err == nil {
			log.Printf("worker resubscribed consumer=%s queue=%s", consumerName, queueName)
			return deliveries, 500 * time.Millisecond, nil
		}
		log.Printf("worker resubscribe failed consumer=%s queue=%s err=%v", consumerName, queueName, err)
		select {
		case <-ctx.Done():
			return nil, backoff, ctx.Err()
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func handleFeedDelivery(ctx context.Context, broker mqRecoveryBroker, posts feedDistributor, delivery amqp.Delivery) {
	var event mq.PostPublishedEvent
	if err := json.Unmarshal(delivery.Body, &event); err != nil {
		log.Printf("feed worker decode event failed: body_len=%d err=%v", len(delivery.Body), err)
		if deadLetterErr := broker.DeadLetter(ctx, mq.QueueFeedDistribute, delivery, "invalid_json: "+err.Error()); deadLetterErr != nil {
			log.Printf("feed worker dead-letter invalid JSON failed: err=%v", deadLetterErr)
		}
		metrics.RecordMQConsume(mq.QueueFeedDistribute, metrics.MQResultError)
		return
	}
	if err := validatePostPublishedEvent(event); err != nil {
		log.Printf("feed worker invalid event: event_id=%s err=%v", event.EventID, err)
		if deadLetterErr := broker.DeadLetter(ctx, mq.QueueFeedDistribute, delivery, "invalid_event: "+err.Error()); deadLetterErr != nil {
			log.Printf("feed worker dead-letter invalid event failed: event_id=%s err=%v", event.EventID, deadLetterErr)
		}
		metrics.RecordMQConsume(mq.QueueFeedDistribute, metrics.MQResultError)
		return
	}
	if err := posts.DistributeFeedNow(ctx, event.AuthorID, event.PostID, event.CreatedAt); err != nil {
		log.Printf("feed worker distribute failed: event_id=%s author_id=%d post_id=%d err=%v",
			event.EventID, event.AuthorID, event.PostID, err)
		if retryErr := broker.RetryOrDeadLetter(ctx, mq.QueueFeedDistribute, delivery, err); retryErr != nil {
			log.Printf("feed worker retry/dead-letter failed: event_id=%s err=%v", event.EventID, retryErr)
		}
		metrics.RecordMQConsume(mq.QueueFeedDistribute, metrics.MQResultError)
		return
	}
	if err := delivery.Ack(false); err != nil {
		log.Printf("feed worker ack failed: event_id=%s err=%v", event.EventID, err)
		metrics.RecordMQConsume(mq.QueueFeedDistribute, metrics.MQResultError)
		return
	}
	metrics.RecordMQConsume(mq.QueueFeedDistribute, metrics.MQResultOK)
}
