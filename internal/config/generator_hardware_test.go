package config

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/observiq/blitz/internal/datagen"
)

func TestHardwareConfig(t *testing.T) {
	hardware := func(c HardwareGeneratorConfig) *Generator {
		return &Generator{Type: GeneratorTypeHardware, Hardware: c}
	}
	require.ErrorContains(t, hardware(HardwareGeneratorConfig{}).Validate(), "hardware generator validation failed: rate must be positive, got 0s")
	require.ErrorContains(t, hardware(HardwareGeneratorConfig{Rate: time.Second, Kind: "vm"}).Validate(),
		`kind "vm" is not a machine with hardware of its own, must be one of: system, storage_system, network_system, object_store, backup_appliance, hci_node, mainframe, edge_gateway`)

	g := hardware(HardwareGeneratorConfig{Rate: time.Second})
	require.NoError(t, g.Validate())
	require.Equal(t, datagen.KindSystem, g.Hardware.MachineKind())
	for _, kind := range datagen.MachineKinds() {
		g := hardware(HardwareGeneratorConfig{Rate: time.Second, Kind: string(kind)})
		require.NoError(t, g.Validate())
		require.Equal(t, kind, g.Hardware.MachineKind())
		require.Equal(t, kind == datagen.KindSystem, g.DescribesHost(), "only a system is a host that others share")
	}
	choices := fieldChoices(t, "generator.hardware.kind")
	require.Len(t, choices, len(datagen.MachineKinds()))
	for i, kind := range datagen.MachineKinds() {
		require.Equal(t, string(kind), choices[i])
	}

	require.Error(t, (&Generator{Type: "x"}).Validate())
	require.Contains(t, strings.Split((&Generator{Type: "x"}).Validate().Error(), ", "), "hardware")
}
