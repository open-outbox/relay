package publishers

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-outbox/relay/internal/relay"
	"github.com/open-outbox/relay/internal/telemetry"
)

type failingPublisher struct {
	relay.Publisher
	err error
}

func (f failingPublisher) Publish(context.Context, relay.Event) error { return f.err }

func TestInstrumented_LogsErrorCode(t *testing.T) {
	metrics, err := telemetry.NewMetrics(metricnoop.NewMeterProvider())
	require.NoError(t, err)
	core, logs := observer.New(zapcore.WarnLevel)
	tel := telemetry.Telemetry{
		Logger:  zap.New(core),
		Metrics: metrics,
		Tracer:  tracenoop.NewTracerProvider().Tracer("test"),
		Meter:   metricnoop.NewMeterProvider().Meter("test"),
	}
	event := relay.Event{ID: uuid.New(), Type: "orders.v1"}

	ctx := context.Background()
	coded := &relay.PublishError{Err: errors.New("timed out"), Code: "NATS_PUBLISH_TIMEOUT"}
	_ = NewInstrumented(failingPublisher{err: coded}, tel, "relay-1").Publish(ctx, event)
	_ = NewInstrumented(failingPublisher{err: errors.New("plain")}, tel, "relay-1").
		Publish(ctx, event)

	entries := logs.FilterMessage("publish failed").All()
	require.Len(t, entries, 2)
	assert.Equal(t, "NATS_PUBLISH_TIMEOUT", entries[0].ContextMap()["error_code"])
	assert.NotContains(t, entries[1].ContextMap(), "error_code",
		"errors without a code are logged without the field")
}
