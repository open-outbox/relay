// Package nats publishes relay events to NATS JetStream subjects.
package nats

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/open-outbox/relay/internal/relay"
	"github.com/open-outbox/relay/internal/utils"
	"go.uber.org/zap"
)

// Publisher is a JetStream-powered publisher for At-Least-Once delivery.
// It implements the relay.Publisher interface by publishing messages to NATS subjects
// that are backed by a JetStream stream for durability.
type Publisher struct {
	url               string
	connectionTimeout time.Duration
	publishTimeout    time.Duration
	logger            *zap.Logger

	// mu serializes Connect and Close. closed is atomic as well, because the
	// closed handler reads it from nats.go's callback goroutine.
	mu      sync.Mutex
	closed  atomic.Bool
	session atomic.Pointer[session]
}

// session is one NATS connection and the JetStream context built on it.
// They are stored together, so a reader never sees one without the other.
type session struct {
	conn *nats.Conn
	js   jetstream.JetStream
}

var (
	errNotConnected    = errors.New("nats publisher is not connected")
	errPublisherClosed = errors.New("nats publisher is closed")
)

// New builds a new NATS publisher. No connection is opened here; call Connect.
// Connection events are logged to logger; nil discards them.
func New(
	url string,
	publishTimeout, connectionTimeout time.Duration,
	logger *zap.Logger,
) (*Publisher, error) {

	if url == "" {
		return nil, errors.New("nats url is required")
	}
	if publishTimeout <= 0 {
		return nil, fmt.Errorf("nats publish timeout must be positive, got %s", publishTimeout)
	}
	if connectionTimeout <= 0 {
		return nil, fmt.Errorf(
			"nats connection timeout must be positive, got %s", connectionTimeout,
		)
	}

	if logger == nil {
		logger = zap.NewNop()
	}

	return &Publisher{
		url:               url,
		publishTimeout:    publishTimeout,
		connectionTimeout: connectionTimeout,
		logger:            logger,
	}, nil
}

// Connect opens a connection to the NATS server. The engine calls it at
// startup and again whenever Ping fails, so it handles three cases:
//
//   - No connection yet, or the current one is closed (nats.go stopped
//     reconnecting and will never use it again): open a new connection.
//   - A connection that is connected or reconnecting: do nothing. nats.go
//     reconnects by itself, and opening a second one would leak the first.
//   - Close was called: return an error, so a health check during shutdown
//     cannot reopen the connection.
//
// The connection is named "Open-Outbox-Relay" in NATS monitoring tools.
func (n *Publisher) Connect(_ context.Context) error {
	n.mu.Lock()
	defer n.mu.Unlock()

	if n.closed.Load() {
		return errPublisherClosed
	}
	if s := n.session.Load(); s != nil && !s.conn.IsClosed() {
		return nil
	}

	opts := append([]nats.Option{
		nats.Timeout(n.connectionTimeout),
		nats.Name("Open-Outbox-Relay"),
		nats.MaxReconnects(-1),
		nats.IgnoreAuthErrorAbort(),
		nats.PingInterval(pingInterval),
	}, n.connectionHandlers()...)
	nc, err := nats.Connect(n.url, opts...)
	if err != nil {
		return fmt.Errorf("nats connection failed: %w", err)
	}
	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		return fmt.Errorf("failed to load JetStream: %w", err)
	}
	n.session.Store(&session{conn: nc, js: js})
	return nil
}

// Publish sends an event to NATS JetStream.
// It maps the domain Event.Type to the NATS subject and translates JSON headers
// into NATS message headers.
// It automatically sets the "Nats-Msg-Id" header using the Event ID to enable
// JetStream's built-in idempotent publishing (message deduplication).
//
// If the event type is not a valid subject, there is no open connection or
// the publish fails, it returns a relay.PublishError, classified by
// isNatsErrorRetryable.
func (n *Publisher) Publish(ctx context.Context, event relay.Event) error {
	if err := validateSubject(event.Type); err != nil {
		return &relay.PublishError{Err: err, IsRetryable: false, Code: "INVALID_SUBJECT"}
	}

	s := n.session.Load()
	if s == nil || s.conn.IsClosed() {
		// Retryable: the engine reconnects after its next failed health check.
		return &relay.PublishError{
			Err:         errNotConnected,
			IsRetryable: true,
			Code:        "NATS_NOT_CONNECTED",
		}
	}

	msg, err := newMsg(event)
	if err != nil {
		return err
	}

	pubCtx, cancel := context.WithTimeout(ctx, n.publishTimeout)
	defer cancel()

	if _, err := s.js.PublishMsg(pubCtx, msg); err != nil {
		pubErr := &relay.PublishError{
			Err:         fmt.Errorf("jetstream publish failed: %w", err),
			IsRetryable: isNatsErrorRetryable(err),
			Code:        publishErrorCode(err),
		}
		// The server never answers a publish it denies, so a missing
		// permission also ends here. The reason is only in the log.
		if errors.Is(err, context.DeadlineExceeded) {
			pubErr.Err = fmt.Errorf(
				"jetstream publish failed: no acknowledgement within %s: the server "+
					"may be slow or unreachable, or the Relay's NATS user may not be "+
					"allowed to publish to %q (look for a permissions violation in the "+
					"Relay's log): %w",
				n.publishTimeout, msg.Subject, err,
			)
		}
		return pubErr
	}
	return nil
}

// publishErrorCode names a failed publish for last_error and metrics.
func publishErrorCode(err error) string {
	// No stream listens on the subject, or JetStream is disabled for the
	// account: the two look the same at publish time.
	if errors.Is(err, jetstream.ErrNoStreamResponse) {
		return "NATS_NO_STREAM"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "NATS_PUBLISH_TIMEOUT"
	}
	return "NATS_JS_PUBLISH_ERROR"
}

// validateSubject rejects event types that are not a single literal NATS
// subject. The client only checks for whitespace, so wildcards and empty
// tokens would otherwise reach the server and fail as retryable errors.
func validateSubject(subject string) error {
	if subject == "" {
		return errors.New("event type is empty, so there is no subject to publish to")
	}
	for token := range strings.SplitSeq(subject, ".") {
		switch {
		case token == "":
			return fmt.Errorf("subject %q has an empty token", subject)
		case token == "*" || token == ">":
			return fmt.Errorf(
				"subject %q contains a wildcard, which cannot be published to",
				subject,
			)
		case strings.ContainsAny(token, " \t\r\n"):
			return fmt.Errorf("subject %q contains whitespace", subject)
		}
	}
	return nil
}

const (
	msgIDHeader        = "Nats-Msg-Id"
	partitionKeyHeader = "X-Partition-Key"
	// batchHeaderPrefix starts the headers of JetStream batch publishing
	// (Nats-Batch-Id, Nats-Batch-Sequence, Nats-Batch-Commit). The relay
	// publishes one message at a time, so they can only come from the user.
	batchHeaderPrefix = "Nats-Batch-"
)

// newMsg maps an event to a NATS message. The relay's own headers replace
// user headers of the same name, in any case: NATS header names are
// case-sensitive, so "nats-msg-id" would otherwise be sent next to
// "Nats-Msg-Id" instead of replacing it.
//
// Batch headers are rejected rather than dropped: the producer expects the
// event to be stored atomically with others, and publishing it alone would
// break that without any sign of a problem.
func newMsg(event relay.Event) (*nats.Msg, error) {
	userHeaders, err := event.HeaderMap()
	if err != nil {
		return nil, err
	}

	msg := nats.NewMsg(event.Type)
	msg.Data = event.Payload

	pkey := event.GetPartitionKey()
	for key, value := range userHeaders {
		if err := validateHeaderName(key); err != nil {
			return nil, relay.InvalidHeadersError(err)
		}
		if hasPrefixFold(key, batchHeaderPrefix) {
			return nil, relay.InvalidHeadersError(fmt.Errorf(
				"header %q is reserved for JetStream batch publishing, "+
					"which the relay does not support", key,
			))
		}
		if strings.EqualFold(key, msgIDHeader) ||
			(pkey != "" && strings.EqualFold(key, partitionKeyHeader)) {
			continue
		}
		msg.Header.Set(key, value)
	}

	msg.Header.Set(msgIDHeader, event.ID.String())
	if pkey != "" {
		msg.Header.Set(partitionKeyHeader, pkey)
	}
	return msg, nil
}

// hasPrefixFold reports whether s starts with prefix, ignoring case.
func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

// validateHeaderName rejects names that would corrupt the header block,
// which is written as "Name: value" lines. Values need no check: the
// client replaces CR and LF in them with spaces.
func validateHeaderName(name string) error {
	if name == "" {
		return errors.New("header name is empty")
	}
	for i := 0; i < len(name); i++ {
		if c := name[i]; c <= ' ' || c == ':' || c >= 0x7f {
			return fmt.Errorf(
				"header name %q is not valid for NATS: "+
					"it must be printable ASCII without spaces or colons", name,
			)
		}
	}
	return nil
}

// Close shuts down the NATS connection. Connect fails afterwards, so the
// publisher cannot be reopened.
func (n *Publisher) Close(_ context.Context) error {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.closed.Store(true)
	if s := n.session.Load(); s != nil {
		s.conn.Close()
	}
	return nil
}

// pingInterval is how often nats.go pings the server on its own. It
// reconnects after MaxPingsOut (2) pings go unanswered, so a connection that
// stops responding without being closed is replaced within 40-60s. With the
// default of 2 minutes, that takes 4-6 minutes.
const pingInterval = 20 * time.Second

// Ping reports whether the NATS server answers. It checks the connection's
// status, then makes one round trip over it: a connection whose server stops
// answering without closing it, as after a network partition, still reports
// CONNECTED until nats.go's own pings time out.
//
// Ping never reconnects, so health checks have no side effects. The round
// trip is limited to the connection timeout, since the engine calls Ping with
// a context that has no deadline.
func (n *Publisher) Ping(ctx context.Context) error {
	s := n.session.Load()
	if s == nil {
		return errNotConnected
	}
	if status := s.conn.Status(); status != nats.CONNECTED {
		return fmt.Errorf("nats connection status is %s", status.String())
	}

	ctx, cancel := context.WithTimeout(ctx, n.connectionTimeout)
	defer cancel()
	if err := s.conn.FlushWithContext(ctx); err != nil {
		return fmt.Errorf("nats server did not answer: %w", err)
	}
	return nil
}

// permanentErrorCodes are the JetStream API errors a publish returns when
// the message itself can never be stored: something in its payload or
// headers is invalid, or asks for a feature the stream has turned off. Each
// affects only the event that caused it, so marking it dead lets every other
// event keep flowing.
//
// Errors that would hit every event, such as a missing stream or disabled
// JetStream, are not listed: they stay retryable, so a configuration mistake
// does not move the whole outbox to DEAD.
//
// Codes the jetstream package exports use its constants. The others are
// numbers, named after the server's constants in nats-server's errors.json.
//
// A retry after a lost ack is not affected by the header checks:
// the server answers a Nats-Msg-Id it has already stored with a duplicate
// ack before it checks them, as long as the retry falls inside the stream's
// duplicate window.
var permanentErrorCodes = map[jetstream.ErrorCode]struct{}{
	// Size limits.
	jetstream.JSErrCodeStreamMessageExceedsMaximum: {}, // larger than the stream's max_msg_size
	10097: {}, // JSStreamHeaderExceedsMaximumErr: headers larger than 64 KB

	// Nats-Expected-* headers that do not match the stream.
	10060: {}, // JSStreamNotMatchErr: Nats-Expected-Stream
	10070: {}, // JSStreamWrongLastMsgIDErrF: Nats-Expected-Last-Msg-Id
	jetstream.JSErrCodeStreamWrongLastSequence:         {}, // Nats-Expected-Last-(Subject-)Sequence
	jetstream.JSErrCodeStreamWrongLastSequenceConstant: {}, // the same, on replicated streams
	10193: {}, // JSStreamExpectedLastSeqPerSubjectInvalid: subject given without a sequence

	// Per-message TTL (Nats-TTL).
	10165: {}, // JSMessageTTLInvalidErr
	10166: {}, // JSMessageTTLDisabledErr

	// Counters (Nats-Incr).
	10168: {}, // JSMessageIncrDisabledErr
	10169: {}, // JSMessageIncrMissingErr
	10170: {}, // JSMessageIncrPayloadErr
	10171: {}, // JSMessageIncrInvalidErr

	// Message schedules (Nats-Schedule-*).
	jetstream.JSErrCodeMessageSchedulesDisabled: {},
	jetstream.JSErrCodeSchedulePatternInvalid:   {},
	jetstream.JSErrCodeScheduleTargetInvalid:    {},
	jetstream.JSErrCodeScheduleTTLInvalid:       {},
	jetstream.JSErrCodeScheduleRollupInvalid:    {},
	jetstream.JSErrCodeScheduleSourceInvalid:    {},
	10212:                                       {}, // JSMessageSchedulesSchedulerInvalidErr
	10223:                                       {}, // JSMessageSchedulesTimeZoneInvalidErr

	// Nats-Stream-Source on a message that was not sourced from another stream.
	10227: {}, // JSMessageSourceHdrNotAllowedErr
}

// isNatsErrorRetryable reports whether publishing the same event again can
// succeed.
//
// Only errors caused by the message itself are permanent. Everything else,
// including a missing stream, disabled JetStream and permission errors, can
// be fixed without changing the event, so it stays retryable, as it does for
// Kafka.
func isNatsErrorRetryable(err error) bool {
	if err == nil {
		return false
	}

	if utils.IsContextErr(err) {
		return true
	}

	var jsErr jetstream.JetStreamError
	if errors.As(err, &jsErr) {
		if apiErr := jsErr.APIError(); apiErr != nil {
			_, permanent := permanentErrorCodes[apiErr.ErrorCode]
			return !permanent
		}
		return true
	}

	switch {
	case errors.Is(err, nats.ErrMaxPayload),
		errors.Is(err, nats.ErrBadSubject),
		errors.Is(err, nats.ErrBadHeaderMsg),
		errors.Is(err, nats.ErrInvalidMsg):
		return false
	}

	return true
}
