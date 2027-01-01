package config

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/observiq/blitz/internal/datagen"
)

// HardwareGeneratorConfig contains configuration for the hardware generator. It
// has no workers, because one machine has one set of readings, and no seed,
// because they follow from the environment.
type HardwareGeneratorConfig struct {
	// Rate is the scrape interval.
	Rate time.Duration `yaml:"rate,omitempty" mapstructure:"rate,omitempty"`
	// Kind is the kind of machine to report on, one of datagen.MachineKinds.
	// Empty means a system.
	Kind string `yaml:"kind,omitempty" mapstructure:"kind,omitempty"`
}

// Validate validates the hardware generator configuration.
func (c *HardwareGeneratorConfig) Validate() error {
	if c.Rate <= 0 {
		return fmt.Errorf("rate must be positive, got %v", c.Rate)
	}
	kinds := datagen.MachineKinds()
	if slices.Contains(kinds, c.MachineKind()) {
		return nil
	}
	var names []string
	for _, k := range kinds {
		names = append(names, string(k))
	}
	return fmt.Errorf("kind %q is not a machine with hardware of its own, must be one of: %s", c.Kind, strings.Join(names, ", "))
}

// MachineKind returns the configured kind.
func (c *HardwareGeneratorConfig) MachineKind() datagen.MachineKind {
	return cmp.Or(datagen.MachineKind(c.Kind), datagen.KindSystem)
}
