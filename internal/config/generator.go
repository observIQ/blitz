package config

import (
	"fmt"
)

// GeneratorType represents the type of generator
type GeneratorType string

const (
	// GeneratorTypeNop represents NOP generator
	GeneratorTypeNop GeneratorType = "nop"
	// GeneratorTypeJSON represents JSON generator
	GeneratorTypeJSON GeneratorType = "json"
	// GeneratorTypeWinevt represents Windows Event XML generator
	GeneratorTypeWinevt GeneratorType = "winevt"
	// GeneratorTypePaloAlto represents Palo Alto syslog generator
	GeneratorTypePaloAlto GeneratorType = "palo-alto"
	// GeneratorTypeApache represents Apache Common Log Format generator
	GeneratorTypeApache GeneratorType = "apache-common"
	// GeneratorTypeApacheCombined represents Apache Combined Log Format generator
	GeneratorTypeApacheCombined GeneratorType = "apache-combined"
	// GeneratorTypeApacheError represents Apache Error Log Format generator
	GeneratorTypeApacheError GeneratorType = "apache-error"
	// GeneratorTypeNginx represents NGINX Combined Log Format generator
	GeneratorTypeNginx GeneratorType = "nginx"
	// GeneratorTypePostgres represents PostgreSQL log format generator
	GeneratorTypePostgres GeneratorType = "postgres"
	// GeneratorTypeKubernetes represents Kubernetes container log format generator
	GeneratorTypeKubernetes GeneratorType = "kubernetes"
	// GeneratorTypeFile represents File generator
	GeneratorTypeFile GeneratorType = "filegen"
	// GeneratorTypeOkta represents Okta System Log generator
	GeneratorTypeOkta GeneratorType = "okta"
	// GeneratorTypeHostMetrics represents Host Metrics generator
	GeneratorTypeHostMetrics GeneratorType = "hostmetrics"
	// GeneratorTypeHardware represents Hardware generator
	GeneratorTypeHardware GeneratorType = "hardware"
	// GeneratorTypeTraces represents Traces generator
	GeneratorTypeTraces GeneratorType = "traces"
	// GeneratorTypeWel represents Windows Event Log generator
	GeneratorTypeWel GeneratorType = "wel"
	// GeneratorTypeFIX represents the FIX (Financial Information
	// eXchange) protocol generator
	GeneratorTypeFIX GeneratorType = "fix"
	// GeneratorTypeFlow represents the network flow (NetFlow/IPFIX/sFlow)
	// generator
	GeneratorTypeFlow GeneratorType = "flow"
	// GeneratorTypeF5 represents the multi-product F5 log generator
	GeneratorTypeF5 GeneratorType = "f5"
)

// Generator contains configuration for log generators
type Generator struct {
	// Type specifies the generator type (json)
	Type GeneratorType `yaml:"type,omitempty" mapstructure:"type,omitempty"`
	// Count is the number of records to deliver (0 = unlimited). In a generators: list
	// it is that of the entry.
	Count int `yaml:"count,omitempty" mapstructure:"count,omitempty"`
	// Machine is a label placing the generator: entries with the same label
	// describe one simulated machine. Empty leaves the choice of machine to
	// the environment. It is not a hostname.
	Machine string `yaml:"machine,omitempty" mapstructure:"machine,omitempty"`
	// JSON contains JSON generator configuration
	JSON JSONGeneratorConfig `yaml:"json,omitempty" mapstructure:"json,omitempty"`
	// Winevt contains Windows Event generator configuration
	Winevt WinevtGeneratorConfig `yaml:"winevt,omitempty" mapstructure:"winevt,omitempty"`
	// PaloAlto contains Palo Alto generator configuration
	PaloAlto PaloAltoGeneratorConfig `yaml:"palo-alto,omitempty" mapstructure:"palo-alto,omitempty"`
	// Apache contains Apache generator configuration
	Apache ApacheGeneratorConfig `yaml:"apache-common,omitempty" mapstructure:"apache-common,omitempty"`
	// ApacheCombined contains Apache Combined generator configuration
	ApacheCombined ApacheCombinedGeneratorConfig `yaml:"apache-combined,omitempty" mapstructure:"apache-combined,omitempty"`
	// ApacheError contains Apache Error generator configuration
	ApacheError ApacheErrorGeneratorConfig `yaml:"apache-error,omitempty" mapstructure:"apache-error,omitempty"`
	// Nginx contains NGINX generator configuration
	Nginx NginxGeneratorConfig `yaml:"nginx,omitempty" mapstructure:"nginx,omitempty"`
	// Postgres contains PostgreSQL generator configuration
	Postgres PostgresGeneratorConfig `yaml:"postgres,omitempty" mapstructure:"postgres,omitempty"`
	// Kubernetes contains Kubernetes container log generator configuration
	Kubernetes KubernetesGeneratorConfig `yaml:"kubernetes,omitempty" mapstructure:"kubernetes,omitempty"`
	// Filegen contains File generator configuration
	Filegen FileGeneratorConfig `yaml:"filegen,omitempty" mapstructure:"filegen,omitempty"`
	// Okta contains Okta System Log generator configuration
	Okta OktaGeneratorConfig `yaml:"okta,omitempty" mapstructure:"okta,omitempty"`
	// HostMetrics contains Host Metrics generator configuration
	HostMetrics HostMetricsGeneratorConfig `yaml:"hostmetrics,omitempty" mapstructure:"hostmetrics,omitempty"`
	// Hardware contains Hardware generator configuration
	Hardware HardwareGeneratorConfig `yaml:"hardware,omitempty" mapstructure:"hardware,omitempty"`
	// Traces contains Traces generator configuration
	Traces TracesGeneratorConfig `yaml:"traces,omitempty" mapstructure:"traces,omitempty"`
	// Wel contains Windows Event Log generator configuration
	Wel WelGeneratorConfig `yaml:"wel,omitempty" mapstructure:"wel,omitempty"`
	// FIX contains FIX generator configuration
	FIX FIXGeneratorConfig `yaml:"fix,omitempty" mapstructure:"fix,omitempty"`
	// Flow contains network flow generator configuration
	Flow FlowGeneratorConfig `yaml:"flow,omitempty" mapstructure:"flow,omitempty"`
	// F5 contains F5 multi-product generator configuration
	F5 F5GeneratorConfig `yaml:"f5,omitempty" mapstructure:"f5,omitempty"`
}

// Validate validates the generator configuration
func (g *Generator) Validate() error {
	if g.Count < 0 {
		return fmt.Errorf("generator count must be 0 or greater, got %d", g.Count)
	}

	// Allow empty type - defaults will be applied by override system
	if g.Type == "" {
		return nil
	}

	switch g.Type {
	case GeneratorTypeNop:
		// NOP generator requires no additional validation
	case GeneratorTypeJSON:
		if err := g.JSON.Validate(); err != nil {
			return fmt.Errorf("JSON generator validation failed: %w", err)
		}
	case GeneratorTypeWinevt:
		if err := g.Winevt.Validate(); err != nil {
			return fmt.Errorf("winevt generator validation failed: %w", err)
		}
	case GeneratorTypePaloAlto:
		if err := g.PaloAlto.Validate(); err != nil {
			return fmt.Errorf("palo-alto generator validation failed: %w", err)
		}
	case GeneratorTypeApache:
		if err := g.Apache.Validate(); err != nil {
			return fmt.Errorf("apache generator validation failed: %w", err)
		}
	case GeneratorTypeApacheCombined:
		if err := g.ApacheCombined.Validate(); err != nil {
			return fmt.Errorf("apache-combined generator validation failed: %w", err)
		}
	case GeneratorTypeApacheError:
		if err := g.ApacheError.Validate(); err != nil {
			return fmt.Errorf("apache-error generator validation failed: %w", err)
		}
	case GeneratorTypeNginx:
		if err := g.Nginx.Validate(); err != nil {
			return fmt.Errorf("nginx generator validation failed: %w", err)
		}
	case GeneratorTypePostgres:
		if err := g.Postgres.Validate(); err != nil {
			return fmt.Errorf("postgres generator validation failed: %w", err)
		}
	case GeneratorTypeKubernetes:
		if err := g.Kubernetes.Validate(); err != nil {
			return fmt.Errorf("kubernetes generator validation failed: %w", err)
		}
	case GeneratorTypeFile:
		if err := g.Filegen.Validate(); err != nil {
			return fmt.Errorf("filegen generator validation failed: %w", err)
		}
	case GeneratorTypeOkta:
		if err := g.Okta.Validate(); err != nil {
			return fmt.Errorf("okta generator validation failed: %w", err)
		}
	case GeneratorTypeHostMetrics:
		if err := g.HostMetrics.Validate(); err != nil {
			return fmt.Errorf("hostmetrics generator validation failed: %w", err)
		}
	case GeneratorTypeHardware:
		if err := g.Hardware.Validate(); err != nil {
			return fmt.Errorf("hardware generator validation failed: %w", err)
		}
	case GeneratorTypeTraces:
		if err := g.Traces.Validate(); err != nil {
			return fmt.Errorf("traces generator validation failed: %w", err)
		}
	case GeneratorTypeWel:
		if err := g.Wel.Validate(); err != nil {
			return fmt.Errorf("wel generator validation failed: %w", err)
		}
	case GeneratorTypeFIX:
		if err := g.FIX.Validate(); err != nil {
			return fmt.Errorf("fix generator validation failed: %w", err)
		}
	case GeneratorTypeFlow:
		if err := g.Flow.Validate(); err != nil {
			return fmt.Errorf("flow generator validation failed: %w", err)
		}
	case GeneratorTypeF5:
		if err := g.F5.Validate(); err != nil {
			return fmt.Errorf("f5 generator validation failed: %w", err)
		}
	default:
		return fmt.Errorf("invalid generator type: %s, must be one of: nop, json, winevt, palo-alto, apache-common, apache-combined, apache-error, nginx, postgres, kubernetes, filegen, okta, hostmetrics, hardware, traces, wel, fix, flow, f5", g.Type)
	}

	return nil
}
