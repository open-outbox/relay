package nats

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func newObservedPublisher(t *testing.T) (*Publisher, *observer.ObservedLogs) {
	t.Helper()
	core, logs := observer.New(zapcore.DebugLevel)
	p, err := New("nats://127.0.0.1:1", time.Second, time.Second, zap.New(core))
	require.NoError(t, err)
	return p, logs
}

// permissionErr is what nats.go passes to the error handler for a denied
// publish.
func permissionErr(subject string) error {
	return fmt.Errorf("%w: Permissions Violation for Publish to %q",
		nats.ErrPermissionViolation, subject)
}

func TestConnectionHandlers_LogLevels(t *testing.T) {
	p, logs := newObservedPublisher(t)

	p.onAsyncError(nil, nil, permissionErr("orders.v1"))
	p.onDisconnect(nil, errors.New("connection reset"))
	p.onDisconnect(nil, nil) // closed on purpose: not logged
	p.onReconnectError(nil, errors.New("connection refused"))
	p.onReconnect(nil)
	p.onClosed(nil) // not closed by Close: nats.go gave up

	p.closed.Store(true)
	p.onClosed(nil) // closed by Close

	var got []string
	for _, e := range logs.All() {
		got = append(got, e.Level.String()+": "+e.Message)
	}
	assert.Equal(t, []string{
		"warn: nats server reported an error",
		"warn: nats connection lost, reconnecting",
		"debug: nats reconnect attempt failed",
		"info: nats connection restored",
		"warn: nats connection closed after a fatal error, reopening on the next health check",
		"info: nats connection closed",
	}, got)
}

func TestNew_NilLoggerDiscards(t *testing.T) {
	p, err := New("nats://127.0.0.1:1", time.Second, time.Second, nil)
	require.NoError(t, err)
	assert.NotPanics(t, func() { p.onAsyncError(nil, nil, permissionErr("orders.v1")) })
}
