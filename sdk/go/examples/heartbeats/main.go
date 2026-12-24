// Command heartbeats is a Blitz plugin that logs a line for each simulated host, once a
// tick. If several instances of Blitz divide the machines between them, each one speaks
// only for its own. docs/PLUGIN_AUTHORING.md explains it.
package main

import (
	"context"

	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
)

// ownHosts returns the hosts that this instance of Blitz speaks for.
func ownHosts(snapshot *blitzplugin.Snapshot) []*environmentv1.System {
	partitions := snapshot.Environment().GetPartitions()
	if len(partitions) == 0 {
		return snapshot.Systems() // Nobody shares the work.
	}
	own := map[string]bool{}
	for _, partition := range partitions {
		if partition.GetInstance() == snapshot.Instance() {
			for _, id := range partition.GetMachineIds() {
				own[id] = true
			}
		}
	}
	var hosts []*environmentv1.System
	for _, host := range snapshot.Systems() {
		if own["system/"+host.GetHostname()] {
			hosts = append(hosts, host)
		}
	}
	return hosts
}

func produce(_ context.Context, tick *blitzplugin.Tick, emit blitzplugin.Emit) error {
	for _, host := range ownHosts(tick.Snapshot) {
		err := emit(blitzplugin.LogRecord{
			Time:     tick.Time,
			Body:     "heartbeat of " + host.GetHostname(),
			Resource: blitzplugin.Attributes{"host.name": host.GetHostname(), "telemetry.source": "heartbeats"},
		}.Record())
		if err != nil {
			return err
		}
	}
	return nil
}

func plugin() blitzplugin.Plugin {
	return blitzplugin.Plugin{
		Name:     "heartbeats",
		Version:  "1.0.0",
		Producer: &blitzplugin.Producer{Produces: []string{blitzplugin.Logs}, Produce: produce},
	}
}

func main() {
	blitzplugin.Serve(plugin())
}
