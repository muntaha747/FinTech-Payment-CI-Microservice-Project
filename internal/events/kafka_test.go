package events

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/muntaha747/fintech-payment-service/internal/payment"
)

func TestEventMessageKeyAndJSON(t *testing.T) {
	event := payment.PaymentEvent{
		EventType:   "payment.created",
		PaymentID:   "pay-123",
		Status:      payment.StatusCompleted,
		AmountMinor: 2599,
		Currency:    "CAD",
		OccurredAt:  time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC),
	}
	msg, err := eventMessage(event)
	if err != nil {
		t.Fatalf("eventMessage: %v", err)
	}
	if string(msg.Key) != "pay-123" {
		t.Fatalf("key must be payment ID for partitioning, got %q", msg.Key)
	}
	var decoded map[string]any
	if err := json.Unmarshal(msg.Value, &decoded); err != nil {
		t.Fatalf("value is not JSON: %v", err)
	}
	if decoded["event_type"] != "payment.created" || decoded["payment_id"] != "pay-123" {
		t.Fatalf("unexpected event JSON: %v", decoded)
	}
}

func TestNewKafkaPublisherValidation(t *testing.T) {
	if _, err := NewKafkaPublisher(nil, "payment-events", "PLAINTEXT"); err == nil {
		t.Fatal("expected error with no brokers")
	}
	if _, err := NewKafkaPublisher([]string{"localhost:9092"}, "payment-events", "SASL"); err == nil {
		t.Fatal("expected error for unsupported security protocol")
	}
	publisher, err := NewKafkaPublisher([]string{"localhost:9092"}, "", "SSL")
	if err != nil {
		t.Fatalf("SSL publisher: %v", err)
	}
	if publisher.topic != "payment-events" {
		t.Fatalf("default topic must be payment-events, got %q", publisher.topic)
	}
	_ = publisher.Close()
}
