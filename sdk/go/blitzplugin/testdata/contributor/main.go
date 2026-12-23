// Command contributor is a plugin for tests. It adds a user to the simulated
// environment, replaces every hostname, and then logs what Blitz made of that.
package main

import (
	"context"
	"fmt"
	"strings"

	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
)

func contribute(_ context.Context, req *blitzplugin.ContributeRequest) (*blitzplugin.Contribution, error) {
	answer := &blitzplugin.Contribution{}
	if req.Granted("environment.users") {
		answer.Environment = &environmentv1.Environment{Users: []*environmentv1.User{{
			Username: "svc-pump", DisplayName: "Pump Service", Upn: "svc-pump@example.com",
			Sid: "S-1-5-21-1-2-3-9001", Dn: "CN=Pump Service,DC=example,DC=com",
		}}}
	}
	if req.Granted("naming.hostname") {
		for _, subject := range req.NameSubjects {
			n := subject.GetIndex()
			answer.Names = append(answer.Names, fmt.Sprintf("m%d-%d", n, req.Random(n).Below(1000)))
		}
	}
	return answer, nil
}

func produce(_ context.Context, tick *blitzplugin.Tick, emit blitzplugin.Emit) error {
	var found []string
	for _, system := range tick.Snapshot.Systems() {
		found = append(found, "host="+system.GetHostname())
	}
	for _, user := range tick.Snapshot.Users() {
		found = append(found, "user="+user.GetUsername())
	}
	return emit(blitzplugin.LogRecord{
		Time: tick.Time, Body: "contributed " + strings.Join(found, " "),
		Resource: blitzplugin.Attributes{"host.name": "contributor", "telemetry.source": "contributor"},
	}.Record())
}

func main() {
	blitzplugin.Serve(blitzplugin.Plugin{
		Name:     "contributor",
		Producer: &blitzplugin.Producer{Produces: []string{blitzplugin.Logs}, Produce: produce},
		DatagenProvider: &blitzplugin.DatagenProvider{
			Contributes: []blitzplugin.Claim{blitzplugin.AddClaim("environment.users"), blitzplugin.OverrideClaim("naming.hostname")},
			Contribute:  contribute,
		},
	})
}
