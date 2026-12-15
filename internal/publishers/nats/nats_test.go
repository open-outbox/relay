package nats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/open-outbox/relay/internal/relay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewMsg_Headers(t *testing.T) {
	id := uuid.New()
	pkey := "order-1"

	msg, err := newMsg(relay.Event{
		ID:           id,
		Type:         "orders.v1",
		PartitionKey: &pkey,
		Payload:      []byte(`{}`),
		Headers: json.RawMessage(`{"tenant":"acme","retry":3,"skip":null,` +
			`"nats-msg-id":"spoofed","x-partition-key":"spoofed"}`),
	})
	require.NoError(t, err)

	// User headers with a relay header's name, in any case, are replaced.
	assert.Equal(t, nats.Header{
		"tenant":          {"acme"},
		"retry":           {"3"},
		"Nats-Msg-Id":     {id.String()},
		"X-Partition-Key": {pkey},
	}, msg.Header)
	assert.Equal(t, "orders.v1", msg.Subject)
}

func TestNewMsg_UserPartitionKeyHeaderKeptWithoutPartitionKey(t *testing.T) {
	msg, err := newMsg(relay.Event{
		Type:    "orders.v1",
		Headers: json.RawMessage(`{"X-Partition-Key":"from-user"}`),
	})
	require.NoError(t, err)
	assert.Equal(t, "from-user", msg.Header.Get("X-Partition-Key"))
}

func TestNewMsg_InvalidHeaders(t *testing.T) {
	tests := map[string]string{
		"empty name":      `{"":"x"}`,
		"space in name":   `{"my header":"x"}`,
		"colon in name":   `{"a:b":"x"}`,
		"newline in name": `{"a\nInjected":"x"}`,
		"non-ASCII name":  `{"café":"x"}`,
		"nested value":    `{"user":{"id":1}}`,
		"batch id":        `{"Nats-Batch-Id":"b1"}`,
		"batch commit":    `{"nats-batch-commit":"1"}`,
	}

	for name, headers := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := newMsg(relay.Event{Type: "orders.v1", Headers: json.RawMessage(headers)})

			var pubErr *relay.PublishError
			require.ErrorAs(t, err, &pubErr)
			assert.False(t, pubErr.IsRetryable)
			assert.Equal(t, "INVALID_HEADERS", pubErr.Code)
		})
	}
}

// Before Connect there is no session: Publish must return a retryable
// error instead of dereferencing a nil connection, and Ping must fail.
func TestPublisher_BeforeConnect(t *testing.T) {
	p, err := New("nats://127.0.0.1:1", time.Second, time.Second, nil)
	require.NoError(t, err)

	err = p.Publish(context.Background(), relay.Event{ID: uuid.New(), Type: "orders.v1"})
	var pErr *relay.PublishError
	require.ErrorAs(t, err, &pErr)
	assert.True(t, pErr.IsRetryable)
	assert.Equal(t, "NATS_NOT_CONNECTED", pErr.Code)

	assert.ErrorIs(t, p.Ping(context.Background()), errNotConnected)
	assert.NoError(t, p.Close(context.Background()), "Close without a connection")
}

// A zero timeout would fail every publish, and every Ping, which would keep
// the engine paused for good.
func TestNew_RejectsNonPositiveTimeouts(t *testing.T) {
	_, err := New("nats://127.0.0.1:1", 0, time.Second, nil)
	assert.ErrorContains(t, err, "publish timeout")
	_, err = New("nats://127.0.0.1:1", time.Second, -time.Second, nil)
	assert.ErrorContains(t, err, "connection timeout")
}

// After Close the engine's health loop must not reopen the connection.
func TestPublisher_ConnectAfterClose(t *testing.T) {
	p, err := New("nats://127.0.0.1:1", time.Second, time.Second, nil)
	require.NoError(t, err)
	require.NoError(t, p.Close(context.Background()))
	assert.ErrorIs(t, p.Connect(context.Background()), errPublisherClosed)
}

func TestValidateSubject(t *testing.T) {
	for _, subject := range []string{"orders", "orders.created", "orders.v1.eu-west", "a*b.c>d"} {
		assert.NoError(t, validateSubject(subject), subject)
	}

	invalid := map[string]string{
		"":                "event type is empty",
		"orders..created": "empty token",
		".orders":         "empty token",
		"orders.":         "empty token",
		"orders.*":        "wildcard",
		"orders.>":        "wildcard",
		"*.created":       "wildcard",
		"orders created":  "whitespace",
		"orders.\tv1":     "whitespace",
	}
	for subject, want := range invalid {
		err := validateSubject(subject)
		require.Error(t, err, subject)
		assert.Contains(t, err.Error(), want, subject)
	}
}

// The subject is checked before the connection: an invalid one can never
// be published, so it is permanent even while disconnected.
func TestPublish_InvalidSubjectIsPermanent(t *testing.T) {
	p, err := New("nats://127.0.0.1:1", time.Second, time.Second, nil)
	require.NoError(t, err)

	err = p.Publish(context.Background(), relay.Event{ID: uuid.New(), Type: "orders.*"})

	var pErr *relay.PublishError
	require.ErrorAs(t, err, &pErr)
	assert.False(t, pErr.IsRetryable)
	assert.Equal(t, "INVALID_SUBJECT", pErr.Code)
}

func TestIsNatsErrorRetryable(t *testing.T) {
	apiErr := func(code jetstream.ErrorCode) error {
		return fmt.Errorf("publish: %w", &jetstream.APIError{ErrorCode: code})
	}

	permanent := map[string]error{
		"max payload": nats.ErrMaxPayload,
		"bad subject": nats.ErrBadSubject,
		"bad header":  nats.ErrBadHeaderMsg,
	}
	for name, err := range permanent {
		assert.False(t, isNatsErrorRetryable(err), name)
	}
	for code := range permanentErrorCodes {
		assert.False(t, isNatsErrorRetryable(apiErr(code)), "code %d", code)
	}

	retryable := map[string]error{
		"no stream":            jetstream.ErrNoStreamResponse,
		"stream not found":     apiErr(jetstream.JSErrCodeStreamNotFound),
		"too many requests":    apiErr(10167),
		"cluster unavailable":  apiErr(10008),
		"store failed":         apiErr(10077),
		"duplicate in flight":  apiErr(10158),
		"stream sealed":        apiErr(10109),
		"counter broken":       apiErr(10172),
		"atomic disabled":      apiErr(10174),
		"jetstream disabled":   jetstream.ErrJetStreamNotEnabled,
		"permission violation": nats.ErrPermissionViolation,
		"authorization":        nats.ErrAuthorization,
		"timeout":              context.DeadlineExceeded,
		"connection closed":    nats.ErrConnectionClosed,
		"unknown":              errors.New("something else"),
	}
	for name, err := range retryable {
		assert.True(t, isNatsErrorRetryable(err), name)
	}
}

func TestPublishErrorCode(t *testing.T) {
	assert.Equal(t, "NATS_NO_STREAM",
		publishErrorCode(fmt.Errorf("wrapped: %w", jetstream.ErrNoStreamResponse)))
	assert.Equal(t, "NATS_PUBLISH_TIMEOUT",
		publishErrorCode(fmt.Errorf("wrapped: %w", context.DeadlineExceeded)))
	assert.Equal(t, "NATS_JS_PUBLISH_ERROR", publishErrorCode(nats.ErrConnectionClosed))
}
