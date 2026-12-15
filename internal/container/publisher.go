package container

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/open-outbox/relay/internal/config"
	"github.com/open-outbox/relay/internal/publishers"
	"github.com/open-outbox/relay/internal/relay"
	"github.com/open-outbox/relay/internal/telemetry"
)

type publisherBuilder func(cfg config.Config, tel telemetry.Telemetry) (relay.Publisher, error)

// publisherBuilders maps PUBLISHER_TYPE to the function that builds that
// publisher. Adding a broker means adding its builder here.
var publisherBuilders = map[string]publisherBuilder{
	"kafka": func(cfg config.Config, _ telemetry.Telemetry) (relay.Publisher, error) {
		return buildKafkaPublisher(cfg)
	},
	"nats": buildNatsPublisher,
	"redis": func(cfg config.Config, _ telemetry.Telemetry) (relay.Publisher, error) {
		return buildRedisPublisher(cfg)
	},
	"stdout": func(config.Config, telemetry.Telemetry) (relay.Publisher, error) {
		return publishers.NewStdout(), nil
	},
	"null": func(config.Config, telemetry.Telemetry) (relay.Publisher, error) {
		return publishers.NewNull(), nil
	},
}

func buildPublisher(cfg *config.Config, tel telemetry.Telemetry) (relay.Publisher, error) {
	build, ok := publisherBuilders[cfg.PublisherType]
	if !ok {
		return nil, fmt.Errorf(
			"unknown publisher type: %s (supported: %s)",
			cfg.PublisherType,
			strings.Join(slices.Sorted(maps.Keys(publisherBuilders)), ", "),
		)
	}
	return build(*cfg, tel)
}
