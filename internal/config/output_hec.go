package config

import (
	"fmt"
	"time"
)

// HEC event format types
const (
	// HECEventFormatRaw sends the raw log message string as the event value
	HECEventFormatRaw = "raw"
	// HECEventFormatParsed uses ParseFunc to send structured JSON as the event value
	HECEventFormatParsed = "parsed"
)

// HEC compression types
const (
	// HECCompressionNone sends requests uncompressed
	HECCompressionNone = "none"
	// HECCompressionGzip compresses requests with gzip
	HECCompressionGzip = "gzip"
)

// MaxHECMaxContentLength is the highest request size limit in bytes, as in the
// collector's Splunk HEC exporter.
const MaxHECMaxContentLength = 800 * 1024 * 1024

// Default HEC output configuration values
const (
	DefaultHECPort            = 8088
	DefaultHECWorkers         = 1
	DefaultHECBatchSize       = 100
	DefaultHECBatchTimeout    = 5 * time.Second
	DefaultHECEventFormat     = HECEventFormatRaw
	DefaultHECEnableACK       = true
	DefaultHECACKPollInterval = 10 * time.Second
	DefaultHECACKTimeout      = 5 * time.Minute
	DefaultHECMaxRetries      = 3
	DefaultHECSource          = "blitz"
	DefaultHECSourceType      = "" // by event
	DefaultHECCompression     = HECCompressionNone
	DefaultHECEnableTLS       = true
)

// HECOutputConfig contains configuration for Splunk HEC output
type HECOutputConfig struct {
	// Host is the target host for HEC connections
	Host string `yaml:"host,omitempty" mapstructure:"host,omitempty"`
	// Port is the target port for HEC connections (default 8088)
	Port int `yaml:"port,omitempty" mapstructure:"port,omitempty"`
	// Token is the Splunk HEC authentication token
	Token string `yaml:"token,omitempty" mapstructure:"token,omitempty"`
	// Workers is the number of worker goroutines for HEC output
	Workers int `yaml:"workers,omitempty" mapstructure:"workers,omitempty"`
	// BatchSize is the maximum number of events per batch
	BatchSize int `yaml:"batchSize,omitempty" mapstructure:"batchSize,omitempty"`
	// BatchTimeout is the maximum time to wait before flushing a partial batch
	BatchTimeout time.Duration `yaml:"batchTimeout,omitempty" mapstructure:"batchTimeout,omitempty"`
	// EventFormat controls how log records are formatted: "raw" or "parsed"
	EventFormat string `yaml:"eventFormat,omitempty" mapstructure:"eventFormat,omitempty"`

	// EnableACK enables Splunk indexer acknowledgement
	EnableACK bool `yaml:"enableAck,omitempty" mapstructure:"enableAck,omitempty"`
	// ACKPollInterval is how often to poll for ACK status
	ACKPollInterval time.Duration `yaml:"ackPollInterval,omitempty" mapstructure:"ackPollInterval,omitempty"`
	// ACKTimeout is how long to wait for an ACK before resending
	ACKTimeout time.Duration `yaml:"ackTimeout,omitempty" mapstructure:"ackTimeout,omitempty"`
	// MaxRetries is the maximum number of resend attempts per batch before dropping
	MaxRetries int `yaml:"maxRetries,omitempty" mapstructure:"maxRetries,omitempty"`

	// Source is the default source metadata for HEC events
	Source string `yaml:"source,omitempty" mapstructure:"source,omitempty"`
	// SourceType is the sourcetype of every HEC event (empty = each event gets that
	// of its log)
	SourceType string `yaml:"sourceType,omitempty" mapstructure:"sourceType,omitempty"`
	// Index is the target index for HEC events (empty = token default)
	Index string `yaml:"index,omitempty" mapstructure:"index,omitempty"`

	// Compression is how to compress requests: "none" or "gzip"
	Compression string `yaml:"compression,omitempty" mapstructure:"compression,omitempty"`
	// MaxContentLength is the maximum size of a request in bytes, after
	// compression (0 = no limit)
	MaxContentLength int `yaml:"maxContentLength,omitempty" mapstructure:"maxContentLength,omitempty"`

	// EnableTLS enables TLS for HEC connections
	EnableTLS bool `yaml:"enableTLS,omitempty" mapstructure:"enableTLS,omitempty"`

	TLS `yaml:",inline"`
}

// Validate validates the HEC output configuration
func (c *HECOutputConfig) Validate() error {
	if err := ValidateHost(c.Host); err != nil {
		return fmt.Errorf("HEC output host validation failed: %w", err)
	}

	if err := ValidatePort(c.Port); err != nil {
		return fmt.Errorf("HEC output port validation failed: %w", err)
	}

	if c.Token == "" {
		return fmt.Errorf("HEC output token cannot be empty")
	}

	if c.Workers <= 0 {
		return fmt.Errorf("HEC output workers must be at least 1, got %d", c.Workers)
	}

	if c.BatchSize < 0 {
		return fmt.Errorf("HEC output batch size cannot be negative, got %d", c.BatchSize)
	}

	if c.BatchTimeout <= 0 {
		return fmt.Errorf("HEC output batch timeout must be greater than 0, got %s", c.BatchTimeout)
	}

	if c.EnableACK && c.ACKPollInterval <= 0 {
		return fmt.Errorf("HEC output ACK poll interval must be greater than 0 with ACK enabled, got %s", c.ACKPollInterval)
	}

	if c.EnableACK && c.ACKTimeout <= 0 {
		return fmt.Errorf("HEC output ACK timeout must be greater than 0 with ACK enabled, got %s", c.ACKTimeout)
	}

	if c.MaxRetries < 0 {
		return fmt.Errorf("HEC output max retries cannot be negative, got %d", c.MaxRetries)
	}

	switch c.EventFormat {
	case "", HECEventFormatRaw, HECEventFormatParsed:
	default:
		return fmt.Errorf("HEC output event format must be one of: raw, parsed; got %q", c.EventFormat)
	}

	switch c.Compression {
	case "", HECCompressionNone, HECCompressionGzip:
	default:
		return fmt.Errorf("HEC output compression must be one of: none, gzip; got %q", c.Compression)
	}

	if c.MaxContentLength < 0 || c.MaxContentLength > MaxHECMaxContentLength {
		return fmt.Errorf("HEC output max content length must be between 0 and %d, got %d", MaxHECMaxContentLength, c.MaxContentLength)
	}

	if c.EnableTLS {
		if err := c.TLS.Validate(); err != nil {
			return fmt.Errorf("HEC output TLS validation failed: %w", err)
		}
	}

	return nil
}
