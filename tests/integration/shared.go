//go:build integration

package integration

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	dockercontainer "github.com/moby/moby/api/types/container"
	"github.com/open-outbox/relay/internal/container"
	"github.com/open-outbox/relay/internal/relay"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/consul"
	"github.com/testcontainers/testcontainers-go/modules/kafka"
	"github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/modules/redis"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	consulImage   = "hashicorp/consul:1.15"
	kafkaImage    = "confluentinc/confluent-local:7.5.0"
	natsImage     = "nats:2.10-alpine"
	postgresImage = "postgres:16-alpine"
	redisImage    = "redis:7-alpine"

	// postgresTemplateDB holds the outbox schema. Tests never connect to it,
	// so it can be cloned with CREATE DATABASE ... TEMPLATE.
	postgresTemplateDB = "outbox_db"
)

// Containers shared by all tests in the package. Each starts the first time
// a test asks for it and is stopped in TestMain (main_test.go), so running a
// single test only starts what that test needs.
var (
	sharedPostgres = &shared[*postgresServer]{start: startPostgresServer}
	sharedKafka    = &shared[string]{start: startKafkaBroker}
	sharedConsul   = &shared[string]{start: startConsul}
	sharedNats     = &shared[string]{start: startNats}
	sharedRedis    = &shared[string]{start: startRedis}
)

type shared[T any] struct {
	start func(ctx context.Context) (T, testcontainers.Container, error)

	once      sync.Once
	value     T
	container testcontainers.Container
	err       error
}

func (s *shared[T]) get(t *testing.T) T {
	t.Helper()
	s.once.Do(func() {
		s.value, s.container, s.err = s.start(context.Background())
	})
	require.NoError(t, s.err, "failed to start shared container")
	return s.value
}

func (s *shared[T]) stop() {
	if s.container != nil {
		terminate(s.container)
	}
}

// terminate removes c without waiting for a graceful stop. Test containers
// hold nothing worth shutting down cleanly, and Kafka takes about 10s to.
// Callers check for nil first: a nil *KafkaContainer is not a nil interface.
func terminate(c testcontainers.Container) {
	_ = c.Terminate(context.Background(), testcontainers.StopTimeout(0))
}

type postgresServer struct {
	admin *sql.DB  // connected to the "postgres" database
	base  *url.URL // connection URL without a database name
}

func (p *postgresServer) connString(database string) string {
	u := *p.base
	u.Path = "/" + database
	return u.String()
}

func startPostgresServer(ctx context.Context) (*postgresServer, testcontainers.Container, error) {
	schemaPath, err := filepath.Abs("../../schema/postgres/open-outbox.sql")
	if err != nil {
		return nil, nil, err
	}

	c, err := postgres.Run(ctx,
		postgresImage,
		postgres.WithDatabase(postgresTemplateDB),
		postgres.WithUsername("user"),
		postgres.WithPassword("pass"),
		postgres.WithInitScripts(schemaPath),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(30*time.Second)),
	)
	if err != nil {
		return nil, c, err
	}

	connStr, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return nil, c, err
	}
	base, err := url.Parse(connStr)
	if err != nil {
		return nil, c, err
	}

	server := &postgresServer{base: base}
	server.admin, err = sql.Open("pgx", server.connString("postgres"))
	if err != nil {
		return nil, c, err
	}
	if err := server.admin.PingContext(ctx); err != nil {
		return nil, c, fmt.Errorf("connect to postgres: %w", err)
	}
	return server, c, nil
}

func startKafkaBroker(ctx context.Context) (string, testcontainers.Container, error) {
	c, err := kafka.Run(ctx, kafkaImage)
	if err != nil {
		return "", c, err
	}
	brokers, err := c.Brokers(ctx)
	if err != nil {
		return "", c, err
	}
	return brokers[0], c, nil
}

func startConsul(ctx context.Context) (string, testcontainers.Container, error) {
	c, err := consul.Run(ctx, consulImage)
	if err != nil {
		return "", c, err
	}
	endpoint, err := c.ApiEndpoint(ctx)
	return endpoint, c, err
}

// natsConfig lets clients without credentials in as a user with every
// permission, so tests connect as before. Tests that need a publish to be
// denied log in as natsLimitedUser, which may not publish to
// natsDeniedSubjects.
const (
	natsConfigPath     = "/etc/nats/relay-tests.conf"
	natsLimitedUser    = "limited"
	natsDeniedSubjects = "relay-tests.denied.>"
	natsConfig         = `port: 4222
jetstream { store_dir: /tmp/jetstream }
authorization {
  users = [
    { user: default, password: default }
    { user: ` + natsLimitedUser + `, password: ` + natsLimitedUser + `,
      permissions: { publish: { deny: ["` + natsDeniedSubjects + `"] } } }
  ]
}
no_auth_user: default
`
)

func startNats(ctx context.Context) (string, testcontainers.Container, error) {
	c, err := nats.Run(ctx, natsImage,
		testcontainers.WithFiles(testcontainers.ContainerFile{
			Reader:            strings.NewReader(natsConfig),
			ContainerFilePath: natsConfigPath,
			FileMode:          0o644,
		}),
		testcontainers.WithWaitStrategy(wait.ForLog("Server is ready")),
		testcontainers.WithConfigModifier(func(conf *dockercontainer.Config) {
			conf.Cmd = []string{"-c", natsConfigPath}
		}),
	)
	if c == nil {
		// Not wrapped in the interface, so callers' nil checks work.
		return "", nil, err
	}
	if err != nil {
		return "", c, err
	}
	url, err := c.ConnectionString(ctx)
	return url, c, err
}

func startRedis(ctx context.Context) (string, testcontainers.Container, error) {
	c, err := redis.Run(ctx, redisImage)
	if err != nil {
		return "", c, err
	}
	endpoint, err := c.Endpoint(ctx, "")
	return "redis://" + endpoint, c, err
}

// startEngine builds the DI container from the current environment and
// starts the engine in the background, with whichever publisher
// PUBLISHER_TYPE selects.
func startEngine(ctx context.Context, t *testing.T) {
	t.Helper()
	di, err := container.BuildContainer(ctx)
	require.NoError(t, err)

	err = di.Invoke(func(engine *relay.Engine) {
		go func() { _ = engine.Start(ctx) }()
	})
	require.NoError(t, err)
}

// startEngineFor starts the engine from the current environment. The
// engine is stopped when the returned context expires or the test ends.
func startEngineFor(t *testing.T, timeout time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	t.Cleanup(cancel)
	startEngine(ctx, t)
	return ctx
}
