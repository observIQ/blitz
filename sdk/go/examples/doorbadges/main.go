// Command doorbadges is a Blitz plugin that produces a log line whenever someone
// opens a door. It is the example in sdk/go/README.md.
package main

import (
	"context"
	"fmt"
	"slices"

	"github.com/observiq/blitz/sdk/go/blitzplugin"
)

type doorBadges struct {
	Doors []string `json:"doors"`
}

func (d *doorBadges) initialize(_ context.Context, req *blitzplugin.InitializeRequest) error {
	d.Doors = nil
	if err := req.Config.Decode(d); err != nil {
		return err
	}
	if d.Doors == nil {
		d.Doors = []string{"lobby"}
	}
	if len(d.Doors) == 0 || slices.Contains(d.Doors, "") {
		return blitzplugin.ConfigErrorf("doors has to be a list with at least one name")
	}
	return nil
}

func (d *doorBadges) produce(_ context.Context, tick *blitzplugin.Tick, emit blitzplugin.Emit) error {
	user := blitzplugin.Choice(tick.Random, tick.Snapshot.Users())
	door := blitzplugin.Choice(tick.Random, d.Doors)
	return emit(blitzplugin.LogRecord{
		Time:         tick.Time,
		Body:         fmt.Sprintf("%s badge accepted user=%s door=%s", tick.Time.Format("2006-01-02T15:04:05Z"), user.GetUsername(), door),
		SeverityText: "INFO",
		Resource:     blitzplugin.Attributes{"host.name": "badge-" + door, "telemetry.source": "door-badges"},
	}.Record())
}

func plugin() blitzplugin.Plugin {
	d := &doorBadges{}
	return blitzplugin.Plugin{
		Name:       "door-badges",
		Version:    "1.0.0",
		Initialize: d.initialize,
		Producer:   &blitzplugin.Producer{Produces: []string{blitzplugin.Logs}, Produce: d.produce},
	}
}

func main() {
	blitzplugin.Serve(plugin())
}
