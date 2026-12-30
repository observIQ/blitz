package config

import (
	"errors"
	"fmt"
	"time"
)

const (
	// DefaultOTLPGrpcHost is the default host for OTLP gRPC connections
	DefaultOTLPGrpcHost = "localhost"
	// DefaultOTLPGrpcPort is the default port for OTLP gRPC connections
	DefaultOTLPGrpcPort = 4317
	// DefaultOTLPGrpcWorkers is the default number of workers for OTLP gRPC output
	DefaultOTLPGrpcWorkers = 1
	// DefaultOTLPGrpcBatchTimeout is the default batch timeout for OTLP gRPC output
	DefaultOTLPGrpcBatchTimeout = 1 * time.Second
	// DefaultOTLPGrpcMaxQueueSize is the default maximum queue size for OTLP gRPC output
	DefaultOTLPGrpcMaxQueueSize = 100
	// DefaultOTLPGrpcMaxExportBatchSize is the default maximum export batch size for OTLP gRPC output
	DefaultOTLPGrpcMaxExportBatchSize = 200
	// DefaultOTLPGrpcRequestTimeout is the default timeout for each gRPC export call
	DefaultOTLPGrpcRequestTimeout = 10 * time.Second
)

// OTLPGrpcOutputConfig contains configuration for OTLP gRPC output
type OTLPGrpcOutputConfig struct {
	// Host is the target host for OTLP gRPC connections
	Host string `yaml:"host,omitempty" mapstructure:"host,omitempty"`
	// Port is the target port for OTLP gRPC connections
	Port int `yaml:"port,omitempty" mapstructure:"port,omitempty"`
	// Workers is the number of worker goroutines for OTLP gRPC output
	Workers int `yaml:"workers,omitempty" mapstructure:"workers,omitempty"`
	// BatchTimeout is the timeout for batching log records
	BatchTimeout time.Duration `yaml:"batchTimeout,omitempty" mapstructure:"batchTimeout,omitempty"`
	// RequestTimeout is the timeout for each individual gRPC export call
	RequestTimeout time.Duration `yaml:"requestTimeout,omitempty" mapstructure:"requestTimeout,omitempty"`
	// MaxQueueSize is the maximum queue size for batching
	MaxQueueSize int `yaml:"maxQueueSize,omitempty" mapstructure:"maxQueueSize,omitempty"`
	// MaxExportBatchSize is the maximum batch size for export
	MaxExportBatchSize int `yaml:"maxExportBatchSize,omitempty" mapstructure:"maxExportBatchSize,omitempty"`

	// EnableTLS enables TLS for OTLP gRPC connections, set up by TLS. It cannot be combined with
	// TLS.Insecure, which turns TLS off.
	EnableTLS bool `yaml:"enableTLS,omitempty" mapstructure:"enableTLS,omitempty"`

	TLS `yaml:",inline"`
}

// Validate validates the OTLP gRPC output configuration
func (c *OTLPGrpcOutputConfig) Validate() error {
	if err := ValidateHost(c.Host); err != nil {
		return fmt.Errorf("OTLP gRPC output host validation failed: %w", err)
	}

	if err := ValidatePort(c.Port); err != nil {
		return fmt.Errorf("OTLP gRPC output port validation failed: %w", err)
	}

	if c.Workers < 0 {
		return fmt.Errorf("OTLP gRPC output workers cannot be negative, got %d", c.Workers)
	}

	if c.MaxQueueSize < 0 {
		return fmt.Errorf("OTLP gRPC output max queue size cannot be negative, got %d", c.MaxQueueSize)
	}

	if c.MaxExportBatchSize < 0 {
		return fmt.Errorf("OTLP gRPC output max export batch size cannot be negative, got %d", c.MaxExportBatchSize)
	}

	if c.BatchTimeout <= 0 {
		return fmt.Errorf("OTLP gRPC output batch timeout must be greater than 0, got %s", c.BatchTimeout)
	}

	if c.RequestTimeout < 0 {
		return fmt.Errorf("OTLP gRPC output request timeout cannot be negative, got %s", c.RequestTimeout)
	}

	if c.EnableTLS && c.Insecure {
		return errors.New("OTLP gRPC output: enableTLS and tls.insecure cannot both be true: tls.insecure turns TLS off, while tls.skipVerify skips only the check of the server certificate")
	}

	if c.EnableTLS {
		if err := c.TLS.Validate(); err != nil {
			return fmt.Errorf("OTLP gRPC output TLS validation failed: %w", err)
		}
	}

	return nil
}
