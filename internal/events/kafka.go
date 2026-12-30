// Package events publishes payment events to Kafka (MSK in AWS).
// Ledger consumes the payment-events topic, so a created/refunded
// payment here becomes visible to the ledger without a direct call.
package events

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/muntaha747/fintech-payment-service/internal/payment"
	"github.com/segmentio/kafka-go"
)

// KafkaPublisher is a payment.EventPublisher backed by kafka-go.
type KafkaPublisher struct {
	writer *kafka.Writer
	topic  string
}

// NewKafkaPublisher creates a producer for brokers (host:port list).
// securityProtocol is PLAINTEXT for a local broker or SSL for MSK TLS
// (port 9094). The writer is synchronous: PublishPaymentEvent returns
// only after the broker acknowledges, so failures are visible in logs
// instead of silently dropped.
func NewKafkaPublisher(brokers []string, topic, securityProtocol string) (*KafkaPublisher, error) {
	if len(brokers) == 0 {
		return nil, fmt.Errorf("at least one Kafka broker is required")
	}
	if topic == "" {
		topic = "payment-events"
	}

	writer := &kafka.Writer{
		Addr:         kafka.TCP(brokers...),
		Topic:        topic,
		Balancer:     &kafka.Hash{}, // same payment ID -> same partition -> ordered per payment
		RequiredAcks: kafka.RequireOne,
		Async:        false,
		WriteTimeout: 5 * time.Second,
		ReadTimeout:  5 * time.Second,
	}

	switch strings.ToUpper(securityProtocol) {
	case "", "PLAINTEXT":
		// Local/plain broker, nothing extra to configure.
	case "SSL", "TLS":
		host, _, err := net.SplitHostPort(brokers[0])
		if err != nil {
			host = brokers[0]
		}
		writer.Transport = &kafka.Transport{
			TLS: &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host},
		}
	default:
		return nil, fmt.Errorf("unsupported KAFKA_SECURITY_PROTOCOL %q (use PLAINTEXT or SSL)", securityProtocol)
	}

	return &KafkaPublisher{writer: writer, topic: topic}, nil
}

// eventMessage builds the Kafka record: key = payment ID, value = the
// event as JSON. Split out so it can be unit tested without a broker.
func eventMessage(event payment.PaymentEvent) (kafka.Message, error) {
	value, err := json.Marshal(event)
	if err != nil {
		return kafka.Message{}, fmt.Errorf("marshal payment event: %w", err)
	}
	return kafka.Message{
		Key:   []byte(event.PaymentID),
		Value: value,
		Time:  event.OccurredAt,
	}, nil
}

// PublishPaymentEvent sends one event to the configured topic.
func (p *KafkaPublisher) PublishPaymentEvent(ctx context.Context, event payment.PaymentEvent) error {
	msg, err := eventMessage(event)
	if err != nil {
		return err
	}
	if err := p.writer.WriteMessages(ctx, msg); err != nil {
		return fmt.Errorf("publish %s to %s: %w", event.EventType, p.topic, err)
	}
	return nil
}

// Close flushes and closes the producer. Call it on shutdown.
func (p *KafkaPublisher) Close() error {
	return p.writer.Close()
}
