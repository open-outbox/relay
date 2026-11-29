// Package config handles the centralized configuration for the Outbox Relay.
// It follows a "Cloud-Native" priority hierarchy:
// 1. System Environment Variables (Highest Priority)
// 2. Local .env file overrides (Development)
// 3. Hardcoded Sanity Defaults (Fallback)
package config

import (
	"fmt"
	"os"
	"reflect"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/viper"

	// Import remote to register remote config providers (Consul, etcd, etc.) with Viper
	_ "github.com/spf13/viper/remote"
)

// Environment represents the operational mode of the relay.
type Environment string

const (
	// Development mode enables extra logging and relaxed security checks.
	Development Environment = "development"
	// Production mode optimizes for performance and strict error handling.
	Production Environment = "production"
)

// DefaultRetryJitter prevents "Thundering Herd" issues by staggering retries.
const DefaultRetryJitter = 0.15

// DefaultTableName is the standard table name for the events if none is provided.
const DefaultTableName = "openoutbox_events"

// Config represents the application's entire configuration state.
// It uses mapstructure tags for automatic type conversion from environment strings.
type Config struct {
	// StorageType determines the type of outbox storage (e.g., "postgres", "mysql").
	//	Default: "postgres"
	StorageType string `mapstructure:"STORAGE_TYPE"`

	// TableName is the name of the outbox table.
	// This allows users to avoid naming collisions in shared databases.
	//	Default: "openoutbox_events"
	StorageTableName string `mapstructure:"STORAGE_TABLE_NAME"`

	// PublisherType determines the message broker or output
	// (e.g., "nats", "kafka", "redis", "stdout").
	//	Default: "stdout"
	PublisherType string `mapstructure:"PUBLISHER_TYPE"`

	// StorageURL is the connection string for the outbox storage in common
	// database URL format (e.g., "postgres://user:pass@host:5432/db").
	StorageURL string `mapstructure:"STORAGE_URL"`

	// PublisherURL is the address or connection string for the message broker (e.g., "kafka:9092").
	PublisherURL string `mapstructure:"PUBLISHER_URL"`

	// PollInterval defines how frequently the engine checks the outbox table for new events.
	//	Default: "500ms"
	PollInterval time.Duration `mapstructure:"POLL_INTERVAL"`

	// BatchSize is the maximum number of events to process in a single iteration.
	//	Default: 100
	BatchSize int `mapstructure:"BATCH_SIZE"`

	// LeaseTimeout is the duration an event remains locked for processing before
	// being considered "stuck" and eligible for reaping.
	//	Default: "3m"
	LeaseTimeout time.Duration `mapstructure:"LEASE_TIMEOUT"`

	// ReapBatchSize is the number of stuck (expired lease) events to reset per cleanup cycle.
	//	Default: 100
	ReapBatchSize int `mapstructure:"REAP_BATCH_SIZE"`

	// PublisherConnectRetryInterval defines how long the engine waits between
	// attempts to connect to the message broker (NATS, Kafka, etc.) during startup.
	// This prevents the relay from crashing if the broker is still booting up.
	// 	Default: "5s"
	PublisherConnectRetryInterval time.Duration `mapstructure:"PUBLISHER_CONNECT_RETRY_INTERVAL"`

	// HealthCheckInterval defines the frequency of background health probes.
	// This determines how quickly the engine detects outages and flips the
	// relay state to Paused or Error.
	// 	Default: "5s"
	HealthCheckInterval time.Duration `mapstructure:"HEALTH_CHECK_INTERVAL"`

	// ShutdownTimeout is the total time the relay may spend shutting down after
	// a termination signal: recording a batch interrupted mid-publish, then
	// closing the publisher and storage. Keep it below the orchestrator's grace
	// period (e.g. Kubernetes terminationGracePeriodSeconds, 30s by default).
	// 	Default: "15s"
	ShutdownTimeout time.Duration `mapstructure:"SHUTDOWN_TIMEOUT"`

	// EnableStats determines whether the engine performs background database
	// scans to calculate backlog metrics (e.g., PENDING counts and oldest age).
	// In high-scale environments with millions of rows, disabling this prevents
	// performance degradation and database I/O saturation.
	// 	Default: "false"
	EnableStats bool `mapstructure:"ENABLE_STATS"`

	// EnableReaper toggles the automated lease cleanup process.
	// 	Default: true
	EnableReaper bool `mapstructure:"ENABLE_REAPER"`

	// ServerPort is the address/port for the HTTP health check and metrics server.
	//	Default: ":8080"
	ServerPort string `mapstructure:"SERVER_PORT"`

	// Environment specifies the mode (development/production) which affects logging and safety checks.
	// Default: "production"
	Environment Environment `mapstructure:"ENVIRONMENT"`

	// RELAY_ID is a unique identifier for this instance, used for
	// locking events in the database to prevent collisions.
	//	Default: os.Hostname()
	RelayID string `mapstructure:"RELAY_ID"`

	// EngineMode determines the operational scope of the relay instance.
	// Options: "default" (full operation), "worker" (event throughput only),
	// "maintenance" (background tasks only).
	//	Default: "default"
	EngineMode string `mapstructure:"ENGINE_MODE"`

	// RetryMaxAttempts is the maximum number of times an event will be
	// retried before being marked as DEAD.
	//	Default: 25
	RetryMaxAttempts int `mapstructure:"RETRY_MAX_ATTEMPTS"`

	// RetryBaseDelay is the starting delay for the exponential backoff strategy.
	//	Default: "1s"
	RetryBaseDelay time.Duration `mapstructure:"RETRY_BASE_DELAY"`

	// RetryMaxDelay is the upper limit for any single retry delay.
	//	Default: "24h"
	RetryMaxDelay time.Duration `mapstructure:"RETRY_MAX_DELAY"`

	// RetryJitter is the randomization factor (0.0 to 1.0) applied to retry delays to
	// prevent "Thundering Herd" issues.
	//	0.15
	RetryJitter float64 `mapstructure:"RETRY_JITTER"`

	// NatsPublishTimeout is the maximum time to wait for the NATS publisher to publish a message to
	// the NATs broker.
	//	Default: "5s"
	NatsPublishTimeout time.Duration `mapstructure:"NATS_PUBLISH_TIMEOUT"`

	// NatsConnectionTimeout is the maximum time to wait for the initial connection
	// and handshake with the NATS server, and for the round trip of each health
	// check.
	//	Default: 5s
	NatsConnectionTimeout time.Duration `mapstructure:"NATS_CONNECTION_TIMEOUT"`

	// RedisConnectionTimeout is the maximum time to wait for the redis client to connect to the
	// redis server.
	//	Default: "5s"
	RedisConnectionTimeout time.Duration `mapstructure:"REDIS_CONNECTION_TIMEOUT"`

	// RedisWriteTimeout is the maximum time allowed for each write operation (XADD)
	// to complete during the engine loop.
	// Default: "1s"
	RedisWriteTimeout time.Duration `mapstructure:"REDIS_WRITE_TIMEOUT"`

	// KafkaClientID identifies the relay to the brokers, e.g. in their logs,
	// quotas and ACL audits.
	//	Default: "open-outbox-relay"
	KafkaClientID string `mapstructure:"KAFKA_CLIENT_ID"`

	// KafkaMaxAttempts is the number of write attempts...
	//	Default: 5
	KafkaMaxAttempts int `mapstructure:"KAFKA_MAX_ATTEMPTS"`

	// KafkaWriteTimeout is the deadline for writing a message batch to Kafka.
	//	Default: "10s"
	KafkaWriteTimeout time.Duration `mapstructure:"KAFKA_WRITE_TIMEOUT"`

	// KafkaReadTimeout is the deadline for reading a response (like ACKs) from the Kafka broker.
	//	Default: "10s"
	KafkaReadTimeout time.Duration `mapstructure:"KAFKA_READ_TIMEOUT"`

	// KafkaConnectionTimeout is the maximum time allowed to establish the initial
	// TCP connection and handshake with the Kafka brokers.
	// 	Default: 10s
	KafkaConnectionTimeout time.Duration `mapstructure:"KAFKA_CONNECTION_TIMEOUT"`

	// KafkaBatchSize defines how many messages the writer collects before flushing to the broker.
	//
	// In this Relay, setting this to 1 is critical to bypass the Kafka client's internal
	// buffering. Since the Relay Engine already batches events at the database level,
	// increasing this value will introduce unnecessary latency (double-batching).
	//
	//	Default: 1
	//	Note: Higher values may significantly decrease delivery speed in single-publish mode.
	KafkaBatchSize int `mapstructure:"KAFKA_BATCH_SIZE"`

	// KafkaBatchBytes is the maximum total size of a batch in bytes before the Kafka writer flushes.
	//	Default: 10485760 (10MB)
	KafkaBatchBytes int64 `mapstructure:"KAFKA_BATCH_BYTES"`

	// KafkaBatchTimeout is the maximum time to wait before flushing a partial batch to Kafka.
	//	Default: "10ms"
	KafkaBatchTimeout time.Duration `mapstructure:"KAFKA_BATCH_TIMEOUT"`

	// KafkaAsync enables non-blocking writes to the Kafka broker.
	//
	// In an Outbox Relay, this is typically set to false to ensure "At-Least-Once"
	// delivery. Enabling async mode increases throughput but risks data loss,
	// as the relay may mark events as delivered before the broker acknowledges them.
	//
	//	Default: false
	//
	//	Caution: Only enable if your system can tolerate potential message loss
	//	in exchange for maximum publishing throughput.
	KafkaAsync bool `mapstructure:"KAFKA_ASYNC"`

	// KafkaCompression specifies the compression algorithm used for
	// messages (none, gzip, snappy, lz4, zstd).
	// 	Default: "snappy"
	KafkaCompression string `mapstructure:"KAFKA_COMPRESSION"`

	// KafkaPartitioner selects the hash used to map a partition key to a
	// partition. Every producer writing the same keys to the same topic must
	// use the same hash, or per-key ordering breaks.
	//
	// Supported values:
	//   - "fnv1a":   FNV-1a, compatible with Sarama (relay default).
	//   - "murmur2": compatible with the Java client, Kafka Streams and Connect.
	//   - "crc32":   compatible with librdkafka (confluent-kafka-go, Python, .NET).
	//
	// Changing it on a live topic moves existing keys to different partitions.
	//	Default: "fnv1a"
	KafkaPartitioner string `mapstructure:"KAFKA_PARTITIONER"`

	// KafkaRequiredAcks defines the number of brokers that must acknowledge a
	// write before the relay considers the message successfully delivered.
	//
	// Supported values:
	//   "all"  - (Highest Durability) Waits for all in-sync replicas to acknowledge.
	//   "one"  - (Balanced) Waits only for the leader to acknowledge.
	//   "none" - (Maximum Speed) Does not wait for any acknowledgment (risks data loss).
	//
	//	Default: "all"
	//
	//	Note: In an Outbox Relay, "all" is the recommended setting to maintain
	//	strict "At-Least-Once" delivery guarantees.
	KafkaRequiredAcks string `mapstructure:"KAFKA_REQUIRED_ACKS"`

	// KafkaTLSEnabled enables TLS for broker connections. Without a CA,
	// the broker certificate is verified against the system trust store,
	// which is what managed Kafka services with public certificates need.
	// TLS is also enabled implicitly when KafkaTLSCA, KafkaTLSCert,
	// KafkaTLSKey or KafkaInsecure is set.
	//	Default: false
	KafkaTLSEnabled bool `mapstructure:"KAFKA_TLS_ENABLED"`

	// KafkaTLSCA can be a filesystem path to a Root CA certificate,
	// a Base64 encoded string of the CA certificate, or the raw PEM data.
	// Used to verify the Kafka broker's identity.

	KafkaTLSCA string `mapstructure:"KAFKA_TLS_CA"`

	// KafkaTLSCert can be a filesystem path to a client certificate,
	// a Base64 encoded string of the certificate, or the raw PEM data.
	// Required for mutual TLS (mTLS) authentication.
	//	Default: ""
	KafkaTLSCert string `mapstructure:"KAFKA_TLS_CERT"`

	// KafkaTLSKey can be a filesystem path to a client private key,
	// a Base64 encoded string of the key, or the raw PEM data.
	// Required for mutual TLS (mTLS) authentication.
	//	Default: ""
	KafkaTLSKey string `mapstructure:"KAFKA_TLS_KEY"`

	// KafkaTLSVersion specifies the minimum TLS version required for the connection.
	// Supported values: "1.0", "1.1", "1.2", "1.3"
	//	Default: "1.2"
	KafkaTLSVersion string `mapstructure:"KAFKA_TLS_VERSION"`

	// KafkaServerName specifies the expected Server Name Indication (SNI)
	// or hostname on the broker certificate. If empty, the broker's
	// connection address is used.
	//	Default: ""
	KafkaServerName string `mapstructure:"KAFKA_SERVER_NAME"`

	// KafkaInsecure bypasses verification of the Kafka broker's TLS
	// certificates. Warning: Enabling this allows potential Man-in-the-Middle
	// attacks and should only be used in local development.
	//  Default: false
	KafkaInsecure bool `mapstructure:"KAFKA_INSECURE"`

	// KafkaSASLMechanism specifies the authentication protocol to use
	// if SASL is required ("plain", "scram-sha-256", "scram-sha-512" or
	// "oauthbearer"). If empty, SASL authentication is disabled.
	//	Default: ""
	KafkaSASLMechanism string `mapstructure:"KAFKA_SASL_MECHANISM"`

	// KafkaUsername is the SASL username used for authentication.
	//	Default: ""
	KafkaUsername string `mapstructure:"KAFKA_USERNAME"`

	// KafkaPassword is the SASL password used for authentication.
	//	Default: ""
	KafkaPassword string `mapstructure:"KAFKA_PASSWORD"`

	// KafkaOAuthTokenURL is the OAuth 2.0 token endpoint used by the
	// "oauthbearer" mechanism (client credentials grant).
	//	Default: ""
	KafkaOAuthTokenURL string `mapstructure:"KAFKA_OAUTH_TOKEN_URL"`

	// KafkaOAuthClientID is the OAuth 2.0 client ID.
	//	Default: ""
	KafkaOAuthClientID string `mapstructure:"KAFKA_OAUTH_CLIENT_ID"`

	// KafkaOAuthClientSecret is the OAuth 2.0 client secret.
	//	Default: ""
	KafkaOAuthClientSecret string `mapstructure:"KAFKA_OAUTH_CLIENT_SECRET"`

	// KafkaOAuthScopes is a comma-separated list of scopes to request.
	//	Default: ""
	KafkaOAuthScopes string `mapstructure:"KAFKA_OAUTH_SCOPES"`

	// KafkaOAuthExtensions is a comma-separated list of key=value SASL
	// extensions sent with the token (e.g. Confluent Cloud's
	// "logicalCluster=lkc-xxx,identityPoolId=pool-xxx").
	//	Default: ""
	KafkaOAuthExtensions string `mapstructure:"KAFKA_OAUTH_EXTENSIONS"`

	// KafkaIdleTimeout is the maximum amount of time an idle connection
	// will remain open before being closed by the transport layer.
	//  Default: 30s
	KafkaIdleTimeout time.Duration `mapstructure:"KAFKA_IDLE_TIMEOUT"`

	// KafkaKeepAlive specifies the keep-alive period for an active network connection.
	//  Default: 30s
	KafkaKeepAlive time.Duration `mapstructure:"KAFKA_KEEP_ALIVE"`

	// KafkaMetadataTopics is a comma-separated list of the topics the relay
	// publishes to. When set, the Kafka client fetches metadata for these
	// topics only, instead of every topic in the cluster, and events for any
	// other topic fail with a retryable error.
	//  Default: "" (all topics)
	KafkaMetadataTopics string `mapstructure:"KAFKA_METADATA_TOPICS"`

	// KafkaMetadataTTL is how often the Kafka client refreshes cluster
	// metadata. Longer values mean fewer metadata requests, but partition
	// leader changes and new partitions are noticed later.
	//  Default: 6s
	KafkaMetadataTTL time.Duration `mapstructure:"KAFKA_METADATA_TTL"`

	// RemoteConfigProvider determines the external source for configuration.
	// Supported providers: "etcd3", "consul", or "firestore".
	//  Default: ""
	RemoteConfigProvider string `mapstructure:"REMOTE_CONFIG_PROVIDER"`

	// RemoteConfigEndpoint is the network address of the configuration provider
	// (e.g., "127.0.0.1:8500" for Consul or "etcd-cluster:2379").
	//  Default: ""
	RemoteConfigEndpoint string `mapstructure:"REMOTE_CONFIG_ENDPOINT"`

	// RemoteConfigPath specifies the key or file path within the provider
	// where the configuration blob is stored (e.g., "/config/relay.yaml").
	//  Default: ""
	RemoteConfigPath string `mapstructure:"REMOTE_CONFIG_PATH"`

	// RemoteConfigType defines the format of the remote configuration blob.
	// This ensures the engine knows how to parse the incoming data (e.g., "yaml", "json").
	//  Default: "yaml"
	RemoteConfigType string `mapstructure:"REMOTE_CONFIG_TYPE"`
}

// Load initializes the Config struct by merging defaults, environment variables,
// and an optional .env file. It prioritizes system environment variables
// to ensure compatibility with Docker and Kubernetes secrets.
func Load() (*Config, error) {
	v := viper.New()

	// Initializing Safe Application Defaults
	// We default to "postgres" and "stdout" to ensure a functional starting point.
	v.SetDefault("STORAGE_TYPE", "postgres")
	v.SetDefault("STORAGE_TABLE_NAME", DefaultTableName)
	v.SetDefault("PUBLISHER_TYPE", "stdout")
	v.SetDefault("POLL_INTERVAL", "500ms")
	v.SetDefault("BATCH_SIZE", 100)
	v.SetDefault("LEASE_TIMEOUT", "3m")
	v.SetDefault("REAP_BATCH_SIZE", 100)
	v.SetDefault("HEALTH_CHECK_INTERVAL", "5s")
	v.SetDefault("SHUTDOWN_TIMEOUT", "15s")
	v.SetDefault("PUBLISHER_CONNECT_RETRY_INTERVAL", "5s")
	v.SetDefault("ENABLE_STATS", false)
	v.SetDefault("ENABLE_REAPER", true)
	v.SetDefault("SERVER_PORT", ":8080")
	v.SetDefault("ENVIRONMENT", Production)

	// Default Retry Policies using the defined Jitter constant.
	v.SetDefault("RETRY_MAX_ATTEMPTS", 25)
	v.SetDefault("RETRY_BASE_DELAY", "1s")
	v.SetDefault("RETRY_MAX_DELAY", "24h")
	v.SetDefault("RETRY_JITTER", DefaultRetryJitter)

	//Nats Relay-Optimized Defaults
	v.SetDefault("NATS_PUBLISH_TIMEOUT", "5s")
	v.SetDefault("NATS_CONNECTION_TIMEOUT", "5s")

	//Redis Relay-Optimized Defaults
	v.SetDefault("REDIS_CONNECTION_TIMEOUT", "5s")
	v.SetDefault("REDIS_WRITE_TIMEOUT", "1s")

	// Kafka Relay-Optimized Defaults
	// We set KAFKA_BATCH_SIZE to 1. Since our Relay Engine already batches
	// messages from the DB, setting this to 1 avoids the Kafka client adding
	// an extra artificial delay waiting for its internal buffer to fill.
	v.SetDefault("KAFKA_BATCH_SIZE", 1)
	v.SetDefault("KAFKA_BATCH_BYTES", 10485760) // 10MB default
	v.SetDefault("KAFKA_BATCH_TIMEOUT", "10ms")
	v.SetDefault("KAFKA_CONNECTION_TIMEOUT", "10s")
	v.SetDefault("KAFKA_CLIENT_ID", "open-outbox-relay")
	v.SetDefault("KAFKA_MAX_ATTEMPTS", 5)
	v.SetDefault("KAFKA_WRITE_TIMEOUT", "10s")
	v.SetDefault("KAFKA_READ_TIMEOUT", "10s")
	v.SetDefault("KAFKA_COMPRESSION", "snappy")
	v.SetDefault("KAFKA_PARTITIONER", "fnv1a")
	v.SetDefault("KAFKA_REQUIRED_ACKS", "all")
	v.SetDefault("KAFKA_ASYNC", false)
	v.SetDefault("KAFKA_TLS_ENABLED", false)
	v.SetDefault("KAFKA_TLS_VERSION", "1.2")
	v.SetDefault("KAFKA_INSECURE", false)
	v.SetDefault("KAFKA_IDLE_TIMEOUT", "30s")
	v.SetDefault("KAFKA_KEEP_ALIVE", "30s")
	v.SetDefault("KAFKA_METADATA_TTL", "6s")

	//Remote config settings
	v.SetDefault("REMOTE_CONFIG_TYPE", "yaml")

	// Bind all struct tags to Viper's internal registry
	if err := bindEnvs(v, Config{}); err != nil {
		return nil, fmt.Errorf("failed to bind env vars: %w", err)
	}

	provider := v.GetString("REMOTE_CONFIG_PROVIDER") // e.g. "consul" or "etcd3"
	endpoint := v.GetString("REMOTE_CONFIG_ENDPOINT")
	path := v.GetString("REMOTE_CONFIG_PATH")

	if provider != "" && endpoint != "" && path != "" {
		v.SetConfigType(v.GetString("REMOTE_CONFIG_TYPE"))

		if err := v.AddRemoteProvider(provider, endpoint, path); err != nil {
			return nil, fmt.Errorf("failed to setup remote provider: %w", err)
		}

		if err := v.ReadRemoteConfig(); err != nil {
			return nil, fmt.Errorf("failed to read remote config: %w", err)
		}
	}

	// Loading Optional Local Configuration from .env
	v.SetConfigFile(".env")
	v.SetConfigType("env")

	if err := v.MergeInConfig(); err != nil {
		// If the file is missing, we proceed silently as this is standard in PROD.
		// os.IsNotExist ensures we don't spam logs in containerized environments.
		if !os.IsNotExist(err) {
			println("WRN: Failed to read existing .env file:", err.Error())
		}
	} else {
		println("INF: Configuration loaded from .env")
	}

	// AutomaticEnv allows OS environment variables to override any file settings.
	// This is the core of the Twelve-Factor App methodology.
	v.AutomaticEnv()

	// Unmarshal processes the raw Viper data into the typed Config struct,
	// automatically parsing durations and integers.
	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return nil, err
	}

	if cfg.RelayID == "" {
		cfg.RelayID = generateRelayID()
	}

	return &cfg, nil
}

func bindEnvs(v *viper.Viper, iface interface{}) error {
	ifaceVal := reflect.ValueOf(iface)
	ifaceType := ifaceVal.Type()

	for i := 0; i < ifaceType.NumField(); i++ {
		field := ifaceType.Field(i)
		tag := field.Tag.Get("mapstructure")
		if tag != "" {
			if err := v.BindEnv(tag); err != nil {
				return err
			}
		}
	}
	return nil
}

func generateRelayID() string {
	hostname, err := os.Hostname()
	if err != nil {
		hostname = "unknown-relay"
	}

	suffix := uuid.New().String()[:4]

	return fmt.Sprintf("%s-%s", hostname, suffix)
}
