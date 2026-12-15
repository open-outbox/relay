//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/moby/moby/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"

	natspub "github.com/open-outbox/relay/internal/publishers/nats"
)

// A paused container keeps its TCP connections open but never answers, like
// a server behind a network partition. The connection still reports
// CONNECTED, so Ping must make a round trip to notice.
func TestNats_PingFailsWhileServerDoesNotAnswer(t *testing.T) {
	ctx := context.Background()

	// Pausing the shared server would break the other tests.
	url, c := setupNatsContainer(t)

	docker, err := testcontainers.NewDockerClientWithOpts(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = docker.Close() })

	pub, err := natspub.New(url, time.Second, time.Second, nil)
	require.NoError(t, err)
	require.NoError(t, pub.Connect(ctx))
	t.Cleanup(func() { _ = pub.Close(ctx) })

	require.NoError(t, pub.Ping(ctx))

	_, err = docker.ContainerPause(ctx, c.GetContainerID(), client.ContainerPauseOptions{})
	require.NoError(t, err)
	// The context has no deadline, as in the engine: Ping must bound the
	// round trip itself.
	assert.ErrorContains(t, pub.Ping(ctx), "did not answer")

	_, err = docker.ContainerUnpause(ctx, c.GetContainerID(), client.ContainerUnpauseOptions{})
	require.NoError(t, err)
	assert.NoError(t, pub.Ping(ctx))
}
