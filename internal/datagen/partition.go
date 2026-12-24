package datagen

import (
	"errors"
	"fmt"
	"slices"
)

// Partition is the part of an environment that one Blitz instance speaks for.
// Every instance holds the whole environment, but only this one's generators
// describe these machines.
type Partition struct {
	// Instance is the name of the Blitz instance.
	Instance string
	// MachineIDs are the Machine.ID of each machine, in the order of
	// Environment.Machines.
	MachineIDs []string
}

// PartitionMap tells which instance speaks for which machine. It never changes
// and is safe for concurrent use.
type PartitionMap struct {
	owner    map[string]string // instance by machine ID
	machines map[string][]Machine
}

// NewPartitionMap reads the partitions of env. It returns an error unless every
// machine is in exactly one of them. An environment without partitions gives an
// empty map, since any instance may speak for any machine.
func NewPartitionMap(env *Environment) (*PartitionMap, error) {
	p := &PartitionMap{owner: map[string]string{}, machines: map[string][]Machine{}}
	if len(env.Partitions) == 0 {
		return p, nil
	}
	machines := env.Machines()
	known := make(map[string]bool, len(machines))
	for _, m := range machines {
		known[m.ID] = true
	}
	seen := map[string]bool{}
	for i, part := range env.Partitions {
		switch {
		case part == nil:
			return nil, fmt.Errorf("partitions[%d] is nil", i)
		case part.Instance == "":
			return nil, fmt.Errorf("partitions[%d] has no instance", i)
		case seen[part.Instance]:
			return nil, fmt.Errorf("instance %q has two partitions", part.Instance)
		}
		seen[part.Instance] = true
		for _, id := range part.MachineIDs {
			if !known[id] {
				return nil, fmt.Errorf("the partition of %q has machine %q, which is not in the environment", part.Instance, id)
			}
			if other, taken := p.owner[id]; taken {
				return nil, fmt.Errorf("machine %q is in the partitions of %q and %q", id, other, part.Instance)
			}
			p.owner[id] = part.Instance
		}
	}
	for _, m := range machines {
		instance, ok := p.owner[m.ID]
		if !ok {
			return nil, fmt.Errorf("machine %q is in no partition", m.ID)
		}
		p.machines[instance] = append(p.machines[instance], m)
	}
	return p, nil
}

// Owner returns the instance that speaks for a machine, by Machine.ID. It
// returns "" for an unknown machine, and for every machine of an environment
// without partitions. It does not allocate.
func (p *PartitionMap) Owner(machineID string) string { return p.owner[machineID] }

// Machines lists the machines that an instance speaks for, in the order of
// Environment.Machines. The list is the caller's to keep.
func (p *PartitionMap) Machines(instance string) []Machine {
	return slices.Clone(p.machines[instance])
}

// SpeakFor makes this copy of the environment choose hosts and devices only
// among the machines of instance's partition. Call it before any generator is
// given a machine.
func (e *Environment) SpeakFor(instance string) error {
	if len(e.Partitions) == 0 {
		return errors.New("the environment has no partitions")
	}
	p, err := NewPartitionMap(e)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(e.Partitions, func(part *Partition) bool { return part.Instance == instance }) {
		return fmt.Errorf("the environment has no partition for instance %q", instance)
	}
	own := map[any]bool{}
	for _, m := range p.machines[instance] {
		own[m.Identity] = true
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.own, e.instance = own, instance
	return nil
}

// Instance returns the instance that this copy of the environment speaks for, or ""
// when SpeakFor was not called.
func (e *Environment) Instance() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.instance
}

// spokenFor returns the test for the machines, each a Machine or its Identity,
// that this copy of the environment may choose.
func (e *Environment) spokenFor() func(identity any) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	own := e.own // never changed once set
	return func(identity any) bool {
		if m, ok := identity.(Machine); ok {
			identity = m.Identity
		}
		return own == nil || own[identity]
	}
}
