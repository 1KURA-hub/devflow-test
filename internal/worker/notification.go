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

type mqRecoveryBroker interface {
	DeadLetter(ctx context.Context, queueName string, delivery amqp.Delivery, reason string) error
	RetryOrDeadLetter(ctx context.Context, queueName string, delivery amqp.Delivery, cause error) error
}

type notificationCreator interface {
	CreateNowWithResult(ctx context.Context, input service.CreateNotificationInput) (bool, error)
}

func StartNotificationConsumer(ctx context.Context, broker *mq.Broker, notifications *service.NotificationService) error {
	if broker == nil {
		return nil
	}
	deliveries, err := broker.Consume(mq.QueueNotificationCreate, "devflow-notification-worker")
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
					log.Printf("notification worker delivery channel closed, waiting to resubscribe")
					var err error
					deliveries, backoff, err = resubscribeConsumer(ctx, broker, mq.QueueNotificationCreate, "devflow-notification-worker", backoff)
					if err != nil {
						return
					}
					continue
				}
				backoff = 500 * time.Millisecond
				handleNotificationDelivery(ctx, broker, notifications, delivery)
			}
		}
	}()
	return nil
}

func handleNotificationDelivery(ctx context.Context, broker mqRecoveryBroker, notifications notificationCreator, delivery amqp.Delivery) {
	var event mq.NotificationEvent
	if err := json.Unmarshal(delivery.Body, &event); err != nil {
		log.Printf("notification worker decode event failed: body_len=%d err=%v", len(delivery.Body), err)
		if deadLetterErr := broker.DeadLetter(ctx, mq.QueueNotificationCreate, delivery, "invalid_json: "+err.Error()); deadLetterErr != nil {
			log.Printf("notification worker dead-letter invalid JSON failed: err=%v", deadLetterErr)
		}
		metrics.RecordMQConsume(mq.QueueNotificationCreate, metrics.MQResultError)
		return
	}
	if err := validateNotificationEvent(event); err != nil {
		log.Printf("notification worker invalid event: event_id=%s err=%v", event.EventID, err)
		if deadLetterErr := broker.DeadLetter(ctx, mq.QueueNotificationCreate, delivery, "invalid_event: "+err.Error()); deadLetterErr != nil {
			log.Printf("notification worker dead-letter invalid event failed: event_id=%s err=%v", event.EventID, deadLetterErr)
		}
		metrics.RecordMQConsume(mq.QueueNotificationCreate, metrics.MQResultError)
		return
	}
	created, err := notifications.CreateNowWithResult(ctx, service.CreateNotificationInput{
		EventID:   event.EventID,
		UserID:    event.UserID,
		ActorID:   event.ActorID,
		Type:      event.Type,
		PostID:    event.PostID,
		CommentID: event.CommentID,
		Content:   event.Content,
	})
	if err != nil {
		log.Printf("notification worker create failed: event_id=%s type=%s user_id=%d actor_id=%d err=%v",
			event.EventID, event.Type, event.UserID, event.ActorID, err)
		if retryErr := broker.RetryOrDeadLetter(ctx, mq.QueueNotificationCreate, delivery, err); retryErr != nil {
			log.Printf("notification worker retry/dead-letter failed: event_id=%s err=%v", event.EventID, retryErr)
		}
		metrics.RecordMQConsume(mq.QueueNotificationCreate, metrics.MQResultError)
		return
	}
	if err := delivery.Ack(false); err != nil {
		log.Printf("notification worker ack failed: event_id=%s err=%v", event.EventID, err)
		metrics.RecordMQConsume(mq.QueueNotificationCreate, metrics.MQResultError)
		return
	}
	if !created {
		metrics.RecordMQConsume(mq.QueueNotificationCreate, metrics.MQResultDuplicate)
		return
	}
	metrics.RecordMQConsume(mq.QueueNotificationCreate, metrics.MQResultOK)
}
