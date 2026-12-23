// Command follower is a plugin for tests. It logs which other instances run, and the
// revision of each change that it was told about. It fails the first one.
package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/observiq/blitz/sdk/go/blitzplugin"
)

func main() {
	// Changes and ticks never overlap, so these need no lock.
	var peers, seen []string
	blitzplugin.Serve(blitzplugin.Plugin{
		Name: "follower",
		Initialize: func(_ context.Context, req *blitzplugin.InitializeRequest) error {
			peers = req.Snapshot.Peers()
			return nil
		},
		EnvironmentChanged: func(_ context.Context, snapshot *blitzplugin.Snapshot) error {
			seen = append(seen, fmt.Sprint(snapshot.Revision()))
			if len(seen) == 1 {
				return errors.New("not this time")
			}
			peers = snapshot.Peers()
			return nil
		},
		Producer: &blitzplugin.Producer{
			Produces: []string{blitzplugin.Logs},
			Produce: func(_ context.Context, tick *blitzplugin.Tick, emit blitzplugin.Emit) error {
				return emit(blitzplugin.LogRecord{
					Time: tick.Time,
					Body: fmt.Sprintf("instance=%s peers=%s changes=%s",
						tick.Snapshot.Instance(), strings.Join(peers, ","), strings.Join(seen, ",")),
					Resource: blitzplugin.Attributes{"host.name": "follower", "telemetry.source": "follower"},
				}.Record())
			},
		},
	})
}
