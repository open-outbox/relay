package nats

import (
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"
)

// connectionHandlers routes nats.go's asynchronous connection events to the
// logger. Without them, server errors such as permission violations go to
// stderr as plain text, and disconnects and reconnects are not reported.
func (n *Publisher) connectionHandlers() []nats.Option {
	return []nats.Option{
		nats.ErrorHandler(n.onAsyncError),
		nats.DisconnectErrHandler(n.onDisconnect),
		nats.ReconnectHandler(n.onReconnect),
		nats.ReconnectErrHandler(n.onReconnectError),
		nats.ClosedHandler(n.onClosed),
	}
}

func (n *Publisher) onAsyncError(_ *nats.Conn, sub *nats.Subscription, err error) {
	fields := []zap.Field{zap.Error(err)}
	if sub != nil {
		fields = append(fields, zap.String("subscription", sub.Subject))
	}
	n.logger.Warn("nats server reported an error", fields...)
}

func (n *Publisher) onDisconnect(_ *nats.Conn, err error) {
	// A nil error means the connection was closed on purpose.
	if err == nil {
		return
	}
	n.logger.Warn("nats connection lost, reconnecting", zap.Error(err))
}

func (n *Publisher) onReconnect(nc *nats.Conn) {
	n.logger.Info("nats connection restored", zap.String("server", nc.ConnectedUrlRedacted()))
}

// onReconnectError runs on every failed attempt, every two seconds during
// an outage, so it only logs at debug level: onDisconnect has already
// reported the outage.
func (n *Publisher) onReconnectError(_ *nats.Conn, err error) {
	n.logger.Debug("nats reconnect attempt failed", zap.Error(err))
}

// onClosed reports a connection that nats.go has given up on. Reconnects
// are unlimited, so besides Close that only happens when the server sends
// an error nats.go treats as fatal, such as one it does not recognize. The
// engine opens a new connection after its next failed health check.
func (n *Publisher) onClosed(nc *nats.Conn) {
	if n.closed.Load() {
		n.logger.Info("nats connection closed")
		return
	}
	n.logger.Warn("nats connection closed after a fatal error, reopening on the next health check",
		zap.Error(nc.LastError()))
}
