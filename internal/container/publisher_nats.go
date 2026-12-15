package container

import (
	"github.com/open-outbox/relay/internal/config"
	"github.com/open-outbox/relay/internal/publishers/nats"
	"github.com/open-outbox/relay/internal/relay"
	"github.com/open-outbox/relay/internal/telemetry"
)

func buildNatsPublisher(cfg config.Config, tel telemetry.Telemetry) (relay.Publisher, error) {
	return nats.New(
		cfg.PublisherURL,
		cfg.NatsPublishTimeout,
		cfg.NatsConnectionTimeout,
		tel.ScopedLogger("nats"),
	)
}
