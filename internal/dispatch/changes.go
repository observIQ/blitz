package dispatch

import (
	"maps"
	"time"

	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"go.uber.org/zap"
)

// changeEffects returns what env's change events do to the telemetry.
func changeEffects(env *datagen.Environment) []condition.Effect {
	if len(env.ChangeEvents)+len(env.UserPrograms) == 0 {
		return nil
	}
	out := versionsAtStart(env)
	for _, c := range env.ChangeEvents {
		back := c.End()
		if c.Outage > 0 {
			out = append(out, condition.Effect{Target: c.Target, From: c.Time, Until: back, Absent: true})
		}
		if c.Rate > 0 || c.ErrorShare > 0 || c.Latency > 0 {
			e := condition.Effect{Target: c.Target, From: back, Rate: c.Rate, ErrorShare: c.ErrorShare, Latency: c.Latency}
			if c.Lasts > 0 {
				e.Until = back.Add(c.Lasts)
			}
			out = append(out, e)
		}
		for _, peer := range c.Peers {
			out = append(out, condition.Effect{Target: peer, From: c.Time, Until: back, Rate: c.PeerRate})
		}
		if c.OS != nil {
			out = append(out, condition.Effect{Target: c.Target, From: back, Attributes: map[string]string{
				"os.version": c.OS.Version, "os.build_id": c.OS.BuildID, "os.description": c.OS.Description,
			}})
		}
		if attrs := versionAttributes(c.Kind, c.Target.Software, c.Subject, c.To); attrs != nil {
			out = append(out, condition.Effect{Target: c.Target, From: back, Attributes: attrs})
		}
	}
	return out
}

// versionAttributes are the resource attributes that tell the version of a
// program or product. A runtime is not a service, so its own version has other
// attributes than that of the program in it.
func versionAttributes(kind datagen.ChangeKind, software, name, version string) map[string]string {
	switch {
	case kind == datagen.ChangeUpgrade && datagen.IsRuntime(software):
		return map[string]string{"process.runtime.version": version}
	case kind == datagen.ChangeUpgrade, kind == datagen.ChangeDeploy:
		return map[string]string{"service.name": name, "service.version": version}
	default:
		return nil
	}
}

// versionsAtStart gives all software its version from before the first event, so
// that there is something to compare with.
func versionsAtStart(env *datagen.Environment) []condition.Effect {
	programs := map[string]*datagen.UserProgram{}
	for _, p := range env.UserPrograms {
		programs[p.Runtime] = p
	}
	var out []condition.Effect
	for _, m := range env.Machines() {
		s, ok := m.Identity.(*datagen.SystemIdentity)
		if !ok {
			continue
		}
		for _, app := range s.Applications {
			attrs := versionAttributes(datagen.ChangeUpgrade, app.Name, app.Name, app.Version)
			if p := programs[app.Name]; p != nil {
				maps.Copy(attrs, versionAttributes(datagen.ChangeDeploy, app.Name, p.Name, p.Version))
			}
			out = append(out, condition.Effect{Target: datagen.Endpoint{MachineID: m.ID, Software: app.Name}, Attributes: attrs})
		}
	}
	return out
}

// logChanges writes the timeline to the log, which is the ground truth to
// compare the telemetry with.
func logChanges(logger *zap.Logger, env *datagen.Environment) {
	if len(env.ChangeEvents) == 0 {
		return
	}
	last := env.ChangeEvents[len(env.ChangeEvents)-1]
	logger.Info("change events planned", zap.Int("events", len(env.ChangeEvents)),
		zap.Time("first", env.ChangeEvents[0].Time), zap.Time("last", last.Time))
	for _, c := range env.ChangeEvents {
		fields := []zap.Field{zap.Time("time", c.Time), zap.String("kind", string(c.Kind)), zap.String("machine", c.Target.MachineID)}
		text := func(key, value string) {
			if value != "" {
				fields = append(fields, zap.String(key, value))
			}
		}
		length := func(key string, d time.Duration) {
			if d > 0 {
				fields = append(fields, zap.Duration(key, d))
			}
		}
		number := func(key string, f float64) {
			if f > 0 {
				fields = append(fields, zap.Float64(key, f))
			}
		}
		text("software", c.Target.Software)
		text("subject", c.Subject)
		text("from", c.From)
		text("to", c.To)
		length("outage", c.Outage)
		length("lasts", c.Lasts)
		number("rate", c.Rate)
		number("error_share", c.ErrorShare)
		number("latency", c.Latency)
		if len(c.Peers) > 0 {
			peers := make([]string, len(c.Peers))
			for i, p := range c.Peers {
				peers[i] = p.MachineID
			}
			fields = append(fields, zap.Strings("peers", peers))
			number("peer_rate", c.PeerRate)
		}
		logger.Info("change event", fields...)
	}
}
