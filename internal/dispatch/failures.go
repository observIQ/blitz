package dispatch

import (
	"slices"
	"time"

	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

const (
	// rateOfHungProgram is how much of its work a program does that hangs. Its
	// processes stay, but their counters stand still.
	rateOfHungProgram = 0.001
	// restartOfHungProgram is how long the restart takes that ends a hang.
	restartOfHungProgram = time.Second
)

// failureEffects returns what env's failures, and all that follows from them, do
// to the telemetry.
func failureEffects(env *datagen.Environment) []condition.Effect {
	var out []condition.Effect
	onFeed := map[string][]string{} // Machine.ID by power feed
	if slices.ContainsFunc(env.Failures, func(f *datagen.Failure) bool { return len(f.Feeds) > 0 }) {
		onFeed = env.MachinesByFeed()
	}
	for _, f := range env.Failures {
		// Every supply on a feed notices, also in a machine that is not a target since
		// only a part of it is in the rack.
		for _, feed := range f.Feeds {
			for _, id := range onFeed[feed] {
				out = append(out, condition.Effect{Target: datagen.Endpoint{MachineID: id}, From: f.Begin(), Until: f.End(), Feed: feed})
			}
		}
		if f.Component != "" {
			e := condition.Effect{Target: f.Targets[0], From: f.Begin(), Until: f.End(), Component: f.Component, Health: condition.HealthFailed}
			if f.Lead > 0 {
				soon := e
				soon.From, soon.Until, soon.Health = f.Time, f.Begin(), condition.HealthPredictedFailure
				out = append(out, soon)
			}
			out = append(out, e)
		}
		if f.State == datagen.FailureDegraded && f.Rate == 0 && f.ErrorShare == 0 && f.Latency == 0 {
			continue // the targets go on as before
		}
		for _, target := range f.Targets {
			if f.Lead > 0 && f.Component == "" { // a component works until it fails
				out = append(out, condition.Effect{Target: target, From: f.Time, Until: f.Begin(), Rate: f.Rate, ErrorShare: f.ErrorShare, Latency: f.Latency})
			}
			e := condition.Effect{Target: target, From: f.Begin(), Until: f.End()}
			switch {
			case !f.State.Silent():
				e.Rate, e.ErrorShare, e.Latency = f.Rate, f.ErrorShare, f.Latency
				if f.State == datagen.FailureFailing && e.ErrorShare == 0 {
					e.ErrorShare = 1
				}
			case f.State == datagen.FailureUnreachable && target.Software != "":
				e.Rate = rateOfHungProgram
			}
			e = inState(e, f.State)
			e.PowerLost = f.PowerLost()
			out = append(out, e)
			if e.Isolated && target.Software != "" {
				restart := e.Until.Add(-restartOfHungProgram)
				if restart.Before(e.From) {
					restart = e.From
				}
				out = append(out, condition.Effect{Target: target, From: restart, Until: e.Until, Absent: true})
			}
		}
	}
	// NewConditions needs the same graph, and fails with this error.
	consequences, _ := datagen.Consequences(env)
	for _, c := range consequences {
		e := condition.Effect{Target: c.On, From: c.From, Until: c.Until, Rate: c.Rate, ErrorShare: c.ErrorShare, Latency: c.Latency, PowerLost: c.PowerLost}
		out = append(out, inState(e, c.State))
		if c.Failover {
			// Its calls must not reach the standby before it has turned to that.
			out = append(out, condition.Effect{Target: link(c.On, c.Requirement), From: c.From, Until: c.Until, Absent: true, Isolated: true})
		}
	}
	return out
}

// inState returns e with what a state means for a target.
func inState(e condition.Effect, s datagen.FailureState) condition.Effect {
	e.Absent, e.Isolated = s.Silent(), s == datagen.FailureUnreachable
	return e
}

// link stands for the way from a program to the servers that meet one of its
// requirements.
func link(from datagen.Endpoint, requirement string) datagen.Endpoint {
	return datagen.Endpoint{MachineID: from.MachineID, Software: from.Software + "\x00" + requirement}
}

// logFailures writes the failures and all that follows from them to the log. It
// is the ground truth to compare the telemetry with. People parse these lines,
// so the messages and the fields stay as docs/environment.md has them.
func logFailures(logger *zap.Logger, env *datagen.Environment) error {
	if len(env.Failures) == 0 {
		return nil
	}
	consequences, err := datagen.Consequences(env)
	if err != nil {
		return err
	}
	last := env.Failures[0].End()
	for _, f := range env.Failures {
		if end := f.End(); end.After(last) {
			last = end
		}
	}
	logger.Info("failures planned", zap.Int("failures", len(env.Failures)), zap.Int("consequences", len(consequences)),
		zap.Int("reach_generators", len(datagen.FailuresOnGenerators(env, consequences))),
		zap.Time("first", env.Failures[0].Time), zap.Time("last_end", last))
	for _, f := range env.Failures {
		fields := []zap.Field{
			zap.String("id", f.ID), zap.String("kind", string(f.Kind)), zap.String("state", string(f.State)),
			zap.Array("targets", endpoints(f.Targets)), zap.Time("start", f.Time), zap.Time("end", f.End()),
		}
		if f.Subject != "" {
			fields = append(fields, zap.String("subject", f.Subject))
		}
		if f.Component != "" {
			fields = append(fields, zap.String("component", f.Component))
		}
		if len(f.Feeds) > 0 {
			fields = append(fields, zap.Strings("feeds", f.Feeds))
		}
		if f.Lead > 0 {
			fields = append(fields, zap.Duration("lead", f.Lead))
		}
		logger.Info("failure", append(fields, factors(f.Rate, f.ErrorShare, f.Latency)...)...)
	}
	for _, c := range consequences {
		fields := []zap.Field{
			zap.Strings("causes", c.Causes), zap.Bool("combined", c.Combined), zap.String("state", string(c.State)),
			zap.String("machine", c.On.MachineID),
		}
		if c.On.Software != "" {
			fields = append(fields, zap.String("software", c.On.Software))
		}
		fields = append(fields, zap.String("requirement", c.Requirement), zap.Array("lost", endpoints(c.Lost)), zap.Bool("failover", c.Failover),
			zap.Time("start", c.From), zap.Time("end", c.Until))
		if len(c.Parts) > 0 {
			fields = append(fields, zap.Strings("parts", c.Parts), zap.Bool("power_lost", c.PowerLost))
		}
		logger.Info("failure consequence", append(fields, factors(c.Rate, c.ErrorShare, c.Latency)...)...)
	}
	return nil
}

// factors are the log fields for the numbers that are set.
func factors(rate, errorShare, latency float64) []zap.Field {
	var out []zap.Field
	for _, f := range []zap.Field{zap.Float64("rate", rate), zap.Float64("error_share", errorShare), zap.Float64("latency", latency)} {
		if f.Integer != 0 {
			out = append(out, f)
		}
	}
	return out
}

// endpoints logs machines and software.
type endpoints []datagen.Endpoint

// MarshalLogArray implements zapcore.ArrayMarshaler.
func (es endpoints) MarshalLogArray(enc zapcore.ArrayEncoder) error {
	for _, e := range es {
		if err := enc.AppendObject(endpoint(e)); err != nil {
			return err // safety net: an endpoint has only strings
		}
	}
	return nil
}

type endpoint datagen.Endpoint

// MarshalLogObject implements zapcore.ObjectMarshaler.
func (e endpoint) MarshalLogObject(enc zapcore.ObjectEncoder) error {
	enc.AddString("machine", e.MachineID)
	if e.Software != "" {
		enc.AddString("software", e.Software)
	}
	return nil
}
