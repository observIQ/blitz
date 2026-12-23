package datagen

import (
	"fmt"
	"time"
)

// Traffic is what every process that shares an environment needs to work out the
// same connections between its machines. See internal/traffic, which does.
type Traffic struct {
	// Start is the origin of the traffic's time. It is EnvironmentOpts.Now, which
	// the change events count from as well. The machines booted a little earlier, at
	// Environment.Start: uptimes and connections count from that.
	Start time.Time
	Seed  int64
}

// ValidateTraffic reports whether the traffic of env, when it has any, starts at a
// time that can be counted from, and not before the simulation. A time.Duration holds
// 292 years.
func ValidateTraffic(env *Environment) error {
	if env.Traffic == nil {
		return nil
	}
	if year := env.Traffic.Start.Year(); year < 1970 || year > 2200 {
		return fmt.Errorf("traffic starts in the year %d, want 1970 to 2200", year)
	}
	if env.Traffic.Start.Before(env.Start) {
		return fmt.Errorf("traffic starts at %s, before the simulation at %s",
			env.Traffic.Start.UTC().Format(time.RFC3339Nano), env.Start.UTC().Format(time.RFC3339Nano))
	}
	return nil
}

// Address returns the interface that the machine's traffic goes through: a
// system's first one, and the management interface of any other machine, whose
// others have no address. It is nil when the machine has none.
func (m Machine) Address() *NetworkInterface {
	var i *NetworkInterface
	switch id := m.Identity.(type) {
	case *SystemIdentity:
		if len(id.Interfaces) > 0 {
			i = &id.Interfaces[0]
		}
	case *StorageSystemIdentity:
		i = id.ManagementInterface
	case *NetworkSystemIdentity:
		i = id.ManagementInterface
	case *ObjectStoreIdentity:
		i = id.ManagementInterface
	case *BackupApplianceIdentity:
		i = id.ManagementInterface
	case *HCINodeIdentity:
		i = id.ManagementInterface
	case *MainframeIdentity:
		i = id.ManagementInterface
	case *EdgeGatewayIdentity:
		i = id.ManagementInterface
	}
	if i == nil || i.IPv4 == "" {
		return nil
	}
	return i
}

// Clock returns how the machine keeps time, or nil when it is always right.
func (m Machine) Clock() *MachineClock { return *m.clock() }

// SyncAfter returns when the machine next asks its upstream for the time, after
// t. It is the synchronization that a TimeCoordinator corrects the clock at.
func (m *MachineClock) SyncAfter(t time.Time) time.Time {
	poll := int64(m.PollSeconds)
	return time.Unix((floorDiv(t.Unix()-m.phase(), poll)+1)*poll+m.phase(), 0).UTC()
}

// Mix64 returns a hash of x: the step of the SplitMix64 generator.
func Mix64(x uint64) uint64 { return mix64(x) }

// HashText returns a hash of s.
func HashText(s string) uint64 { return hashText(s) }

// Runs reports whether s has the named application or service.
func (s *SystemIdentity) Runs(software string) bool {
	return s.runs(software) || s.runsService(software)
}
