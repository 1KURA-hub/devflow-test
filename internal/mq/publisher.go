package mq

import (
	"context"

	"devflow/internal/metrics"
)

type jsonPublisher interface {
	PublishJSON(ctx context.Context, routingKey string, payload any) error
}

type Publisher struct {
	broker jsonPublisher
}

func NewPublisher(broker *Broker) *Publisher {
	if broker == nil {
		return nil
	}
	return &Publisher{broker: broker}
}

func (p *Publisher) PublishNotification(ctx context.Context, event NotificationEvent) error {
	return p.publish(ctx, QueueNotificationCreate, notificationRoutingKey(event.Type), event)
}

func (p *Publisher) PublishPostPublished(ctx context.Context, event PostPublishedEvent) error {
	return p.publish(ctx, QueueFeedDistribute, RoutingKeyPostPublished, event)
}

func (p *Publisher) publish(ctx context.Context, queueName, routingKey string, payload any) error {
	if p == nil || p.broker == nil {
		return nil
	}
	err := p.broker.PublishJSON(ctx, routingKey, payload)
	if err != nil {
		metrics.RecordMQPublish(queueName, metrics.MQResultError)
		return err
	}
	metrics.RecordMQPublish(queueName, metrics.MQResultOK)
	return nil
}

func notificationRoutingKey(notificationType string) string {
	switch notificationType {
	case "follow":
		return RoutingKeyUserFollowed
	case "like":
		return RoutingKeyInteractionLiked
	case "favorite":
		return RoutingKeyInteractionFavorited
	case "comment":
		return RoutingKeyInteractionCommented
	default:
		return "interaction.unknown"
	}
}
