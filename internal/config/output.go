package config

import (
	"fmt"
)

// OutputType represents the type of output
type OutputType string

const (
	// OutputTypeNop represents NOP output
	OutputTypeNop OutputType = "nop"
	// OutputTypeStdout represents stdout output
	OutputTypeStdout OutputType = "stdout"
	// OutputTypeTCP represents TCP output
	OutputTypeTCP OutputType = "tcp"
	// OutputTypeUDP represents UDP output
	OutputTypeUDP OutputType = "udp"
	// OutputTypeSyslog represents Syslog output (wrapping TCP/UDP)
	OutputTypeSyslog OutputType = "syslog"
	// OutputTypeOTLPGrpc represents OTLP gRPC output
	OutputTypeOTLPGrpc OutputType = "otlp-grpc"
	// OutputTypeFile represents File output
	OutputTypeFile OutputType = "file"
	// OutputTypeHEC represents Splunk HEC output
	OutputTypeHEC OutputType = "hec"
	// OutputTypeFlow represents the network flow (NetFlow/IPFIX/sFlow) output
	OutputTypeFlow OutputType = "flow"
	// OutputTypePrometheusRemoteWrite represents Prometheus remote-write output
	OutputTypePrometheusRemoteWrite OutputType = "prometheus-remote-write"
	// OutputTypePrometheusScrape represents Prometheus scrape (pull) output
	OutputTypePrometheusScrape OutputType = "prometheus-scrape"
	// OutputTypeSSE represents Server-Sent Events output
	OutputTypeSSE OutputType = "sse"
)

// Output contains configuration for output destinations
type Output struct {
	// Type specifies the output type (tcp, udp, or otlp-grpc)
	Type OutputType `yaml:"type,omitempty" mapstructure:"type,omitempty"`
	// UDP contains UDP output configuration
	UDP UDPOutputConfig `yaml:"udp,omitempty" mapstructure:"udp,omitempty"`
	// TCP contains TCP output configuration
	TCP TCPOutputConfig `yaml:"tcp,omitempty" mapstructure:"tcp,omitempty"`
	// Syslog contains Syslog output configuration
	Syslog SyslogOutputConfig `yaml:"syslog,omitempty" mapstructure:"syslog,omitempty"`
	// OTLPGrpc contains OTLP gRPC output configuration
	OTLPGrpc OTLPGrpcOutputConfig `yaml:"otlp-grpc,omitempty" mapstructure:"otlp-grpc,omitempty"`
	// File contains File output configuration
	File FileOutputConfig `yaml:"file,omitempty" mapstructure:"file,omitempty"`
	// HEC contains Splunk HEC output configuration
	HEC HECOutputConfig `yaml:"hec,omitempty" mapstructure:"hec,omitempty"`
	// Stdout contains stdout output configuration
	Stdout StdoutOutputConfig `yaml:"stdout,omitempty" mapstructure:"stdout,omitempty"`
	// Flow contains network flow output configuration
	Flow FlowOutputConfig `yaml:"flow,omitempty" mapstructure:"flow,omitempty"`
	// PrometheusRemoteWrite contains Prometheus remote-write output configuration
	PrometheusRemoteWrite PrometheusRemoteWriteOutputConfig `yaml:"prometheus-remote-write,omitempty" mapstructure:"prometheus-remote-write,omitempty"`
	// PrometheusScrape contains Prometheus scrape output configuration
	PrometheusScrape PrometheusScrapeOutputConfig `yaml:"prometheus-scrape,omitempty" mapstructure:"prometheus-scrape,omitempty"`
	// SSE contains Server-Sent Events output configuration
	SSE SSEOutputConfig `yaml:"sse,omitempty" mapstructure:"sse,omitempty"`
}

// Validate validates the output configuration
func (o *Output) Validate() error {
	// Allow empty type - defaults will be applied by override system
	if o.Type == "" {
		return nil
	}

	switch o.Type {
	case OutputTypeNop:
		// NOP output requires no additional validation
	case OutputTypeStdout:
		if err := o.Stdout.Validate(); err != nil {
			return fmt.Errorf("Stdout output validation failed: %w", err)
		}
	case OutputTypeTCP:
		if err := o.TCP.Validate(); err != nil {
			return fmt.Errorf("TCP output validation failed: %w", err)
		}
	case OutputTypeUDP:
		if err := o.UDP.Validate(); err != nil {
			return fmt.Errorf("UDP output validation failed: %w", err)
		}
	case OutputTypeSyslog:
		if err := o.Syslog.Validate(); err != nil {
			return fmt.Errorf("Syslog output validation failed: %w", err)
		}
	case OutputTypeOTLPGrpc:
		if err := o.OTLPGrpc.Validate(); err != nil {
			return fmt.Errorf("OTLP gRPC output validation failed: %w", err)
		}
	case OutputTypeFile:
		if err := o.File.Validate(); err != nil {
			return fmt.Errorf("File output validation failed: %w", err)
		}
	case OutputTypeHEC:
		if err := o.HEC.Validate(); err != nil {
			return fmt.Errorf("HEC output validation failed: %w", err)
		}
	case OutputTypeFlow:
		if err := o.Flow.Validate(); err != nil {
			return fmt.Errorf("flow output validation failed: %w", err)
		}
	case OutputTypePrometheusRemoteWrite:
		if err := o.PrometheusRemoteWrite.Validate(); err != nil {
			return fmt.Errorf("prometheus-remote-write output validation failed: %w", err)
		}
	case OutputTypePrometheusScrape:
		if err := o.PrometheusScrape.Validate(); err != nil {
			return fmt.Errorf("prometheus-scrape output validation failed: %w", err)
		}
	case OutputTypeSSE:
		if err := o.SSE.Validate(); err != nil {
			return fmt.Errorf("sse output validation failed: %w", err)
		}
	default:
		return fmt.Errorf("invalid output type: %s, must be one of: nop, stdout, tcp, udp, syslog, otlp-grpc, file, hec, flow, prometheus-remote-write, prometheus-scrape, sse", o.Type)
	}

	return nil
}
