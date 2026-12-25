package syslog

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/output"
	"github.com/observiq/blitz/output/syslog/ident"
	"github.com/observiq/blitz/output/tcp"
	"github.com/observiq/blitz/output/udp"
	"github.com/observiq/blitz/telemetry"
	"go.uber.org/zap"
)

// RFCMode selects the syslog wire format.
type RFCMode string

const (
	// RFC3164Mode formats messages as RFC 3164.
	RFC3164Mode RFCMode = "3164"
	// RFC5424Mode formats messages as RFC 5424.
	RFC5424Mode RFCMode = "5424"
)

// Transport selects the transport type.
type Transport string

const (
	// TransportTCP sends messages over TCP.
	TransportTCP Transport = "tcp"
	// TransportUDP sends messages over UDP.
	TransportUDP Transport = "udp"
)

// MinDTLSDatagramBytes is the smallest MaxDatagramBytes with DTLS, which takes up to
// udp.DTLSOverhead of it.
const MinDTLSDatagramBytes = 128

// Config controls syslog message formatting and transport behavior.
type Config struct {
	Host string
	Port int

	Transport Transport
	RFC       RFCMode

	Workers int

	// Facility is 0-23
	Facility int

	AppName  string
	Hostname string
	ProcID   string
	MsgID    string

	// UDP-only safety limit. If <= 0, no truncation is attempted.
	// If positive and message exceeds the limit, it will be truncated.
	// With DTLS the limit covers what DTLS adds, and is at least MinDTLSDatagramBytes.
	MaxDatagramBytes int

	// TLSConfig enables TLS over TCP, and DTLS 1.2 (RFC 6012) over UDP. If nil, both are
	// disabled. udp.NewDTLS documents the fields that DTLS uses.
	TLSConfig *tls.Config

	// Telemetry carries the OTel providers blitz routes its self-telemetry
	// through, forwarded to the underlying TCP/UDP transport. The zero value
	// falls back to the process-global providers.
	Telemetry embed.TelemetrySettings
}

// Syslog implements output.Output by formatting records as syslog and delegating transport.
type Syslog struct {
	logger    *zap.Logger
	cfg       Config
	transport output.LogWriter
}

// New creates a Syslog output that delegates to TCP or UDP outputs.
func New(logger *zap.Logger, cfg Config) (*Syslog, error) {
	if logger == nil {
		return nil, fmt.Errorf("logger cannot be nil")
	}
	if cfg.Host == "" {
		return nil, fmt.Errorf("host cannot be empty")
	}
	if cfg.Port <= 0 || cfg.Port > 65535 {
		return nil, fmt.Errorf("port must be between 1 and 65535, got %d", cfg.Port)
	}
	if cfg.Workers <= 0 {
		cfg.Workers = 1
	}
	if cfg.Facility < 0 || cfg.Facility > 23 {
		return nil, fmt.Errorf("facility must be between 0 and 23, got %d", cfg.Facility)
	}
	if cfg.RFC == "" {
		cfg.RFC = RFC5424Mode
	}
	if cfg.Transport == "" {
		cfg.Transport = TransportUDP
	}

	var (
		underlying output.LogWriter
		err        error
	)

	switch strings.ToLower(string(cfg.Transport)) {
	case string(TransportTCP):
		underlying, err = tcp.New(
			logger,
			cfg.Host,
			strconv.Itoa(cfg.Port),
			cfg.Workers,
			cfg.TLSConfig,
			cfg.Telemetry,
		)
		if err != nil {
			return nil, fmt.Errorf("create tcp transport: %w", err)
		}
	case string(TransportUDP):
		port := strconv.Itoa(cfg.Port)
		if cfg.dtls() {
			if cfg.MaxDatagramBytes > 0 && cfg.MaxDatagramBytes < MinDTLSDatagramBytes {
				return nil, fmt.Errorf("max datagram bytes must be at least %d with DTLS, got %d", MinDTLSDatagramBytes, cfg.MaxDatagramBytes)
			}
			underlying, err = udp.NewDTLS(logger, cfg.Host, port, cfg.Workers, cfg.TLSConfig, cfg.Telemetry)
		} else {
			underlying, err = udp.New(logger, cfg.Host, port, cfg.Workers, cfg.Telemetry)
		}
		if err != nil {
			return nil, fmt.Errorf("create udp transport: %w", err)
		}
	default:
		return nil, fmt.Errorf("unsupported transport: %q", cfg.Transport)
	}

	return &Syslog{
		logger:    logger.Named("output-syslog"),
		cfg:       cfg,
		transport: underlying,
	}, nil
}

// newWithTransport is intended for tests.
func newWithTransport(logger *zap.Logger, cfg Config, transport output.LogWriter) *Syslog {
	return &Syslog{
		logger:    logger.Named("output-syslog"),
		cfg:       cfg,
		transport: transport,
	}
}

// WriteLog formats a record as syslog and delegates to the underlying transport.
func (s *Syslog) WriteLog(ctx context.Context, rec output.LogRecord) error {
	formatted, err := s.format(rec)
	if err != nil {
		return err
	}

	// Do not add a newline here. The TCP transport already appends one.
	// UDP transport sends bytes as-is.
	if s.cfg.dtls() {
		formatted = dtlsFrame(formatted, s.cfg.MaxDatagramBytes)
	} else if s.cfg.MaxDatagramBytes > 0 && strings.ToLower(string(s.cfg.Transport)) == string(TransportUDP) {
		if len(formatted) > s.cfg.MaxDatagramBytes {
			formatted = formatted[:s.cfg.MaxDatagramBytes]
		}
	}

	return s.transport.WriteLog(ctx, output.LogRecord{Message: formatted})
}

// dtls reports whether messages go over DTLS.
func (c Config) dtls() bool {
	return c.TLSConfig != nil && strings.ToLower(string(c.Transport)) == string(TransportUDP)
}

// dtlsFrame puts msg in the frame of RFC 6012, section 5.4: its length and a space. With a
// positive maxDatagram it cuts msg so that the frame fits in one record, and in such a
// datagram after DTLS has added its part.
func dtlsFrame(msg string, maxDatagram int) string {
	if maxDatagram > 0 {
		room := min(maxDatagram-udp.DTLSOverhead, udp.MaxDTLSMessage)
		if len(strconv.Itoa(len(msg)))+1+len(msg) > room {
			// The length of the cut message has at most as many digits as room.
			msg = msg[:room-len(strconv.Itoa(room))-1]
		}
	}
	return strconv.Itoa(len(msg)) + " " + msg
}

// Stop delegates to the underlying transport.
func (s *Syslog) Stop(ctx context.Context) error {
	return s.transport.Stop(ctx)
}

func (s *Syslog) format(rec output.LogRecord) (string, error) {
	sev := mapSeverity(rec.Metadata.Severity)
	pri := s.cfg.Facility*8 + sev

	// A device's own syslog line keeps its frame; only a missing PRI is added.
	if rec.Metadata.SyslogFramed {
		msg := sanitizeMessage(rec.Message)
		if hasPRI(msg) {
			return msg, nil
		}
		return fmt.Sprintf("<%d>%s", pri, msg), nil
	}

	ts := rec.Metadata.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}

	switch s.cfg.RFC {
	case RFC3164Mode:
		// RFC 3164: <PRI>TIMESTAMP HOSTNAME APP-NAME[PROCID]: MSG
		// TIMESTAMP uses "Mmm dd hh:mm:ss" with no year, usually local time.
		lt := ts.Local()
		// Ensure day is space-padded to width 2 (Jan _2 15:04:05)
		timestamp := lt.Format("Jan _2 15:04:05")
		hostname := s.hostname(rec)
		app := s.cfg.AppName
		if strings.TrimSpace(app) == "" {
			app = ident.RandomAppName()
		}
		proc := s.cfg.ProcID
		if strings.TrimSpace(proc) == "" {
			proc = ident.RandomProcID()
		}
		msg := sanitizeMessage(rec.Message)

		var appPart string
		if proc != "" {
			appPart = app + "[" + proc + "]"
		} else {
			appPart = app
		}

		return fmt.Sprintf("<%d>%s %s %s: %s", pri, timestamp, hostname, appPart, msg), nil

	case RFC5424Mode:
		// RFC 5424: <PRI>1 TIMESTAMP HOSTNAME APP-NAME PROCID MSGID [STRUCTURED-DATA] MSG
		// Use RFC3339Nano in UTC per spec recommendation.
		utc := ts.UTC().Format(time.RFC3339Nano)
		hostname := s.hostname(rec)
		app := s.cfg.AppName
		if strings.TrimSpace(app) == "" {
			app = ident.RandomAppName()
		}
		proc := s.cfg.ProcID
		if strings.TrimSpace(proc) == "" {
			proc = ident.RandomProcID()
		}
		msgID := s.cfg.MsgID
		if strings.TrimSpace(msgID) == "" {
			msgID = ident.RandomMsgID()
		}
		sd := "-" // no structured data initially
		msg := sanitizeMessage(rec.Message)

		return fmt.Sprintf("<%d>1 %s %s %s %s %s %s %s", pri, utc, hostname, app, proc, msgID, sd, msg), nil
	default:
		return "", fmt.Errorf("unsupported rfc mode: %q", s.cfg.RFC)
	}
}

// hostname is the header HOSTNAME: the configured one, else the record's
// host (its host.name), so one generator's records name one host, else a
// random name.
func (s *Syslog) hostname(rec output.LogRecord) string {
	if h := strings.TrimSpace(s.cfg.Hostname); h != "" {
		return h
	}
	if h, ok := rec.Metadata.Resource["host.name"].(string); ok && h != "" {
		return h
	}
	return ident.RandomHostname()
}

// hasPRI reports whether msg opens with a syslog PRI, <0> through <191>.
func hasPRI(msg string) bool {
	end := strings.IndexByte(msg, '>')
	if !strings.HasPrefix(msg, "<") || end < 2 || end > 4 {
		return false
	}
	digits := msg[1:end]
	// RFC 5424 PRIVAL: digits only, no leading zero except PRI 0 itself.
	if strings.TrimLeft(digits, "0123456789") != "" || (len(digits) > 1 && digits[0] == '0') {
		return false
	}
	n, err := strconv.Atoi(digits)
	return err == nil && n <= 191
}

func mapSeverity(sev string) int {
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "emerg", "panic", "emergency":
		return 0
	case "alert":
		return 1
	case "crit", "critical", "fatal":
		return 2
	case "err", "error":
		return 3
	case "warn", "warning":
		return 4
	case "notice":
		return 5
	case "info", "":
		return 6
	case "debug", "trace":
		return 7
	default:
		return 6
	}
}

func sanitizeMessage(s string) string {
	// Syslog messages should not contain CR or LF
	// Replace with space to avoid breaking framing.
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	// RFC 6587 non-transparent framing is assumed for TCP (newline added by tcp output).
	return s
}

func dashIfEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

// Prevent unused import error if future changes remove net usage.
var _ = net.IPv4len

// SupportedTelemetry returns the telemetry types this output can consume.
func (s *Syslog) SupportedTelemetry() []telemetry.Type {
	return []telemetry.Type{telemetry.Logs}
}

// Ensure Syslog implements output.LogWriter
var _ output.LogWriter = (*Syslog)(nil)

var _ capacity.Raiser = (*Syslog)(nil)

// raiser returns the transport, which is the tcp or the udp output.
func (s *Syslog) raiser() capacity.Raiser { return s.transport.(capacity.Raiser) }

// Measure implements capacity.Output.
func (s *Syslog) Measure(m *capacity.Meter) { s.raiser().Measure(m) }

// RaiseLoad implements capacity.Raiser.
func (s *Syslog) RaiseLoad(workers int) error { return s.raiser().RaiseLoad(workers) }

// CapacityTraits implements capacity.Output. The transport decides what a result proves.
func (s *Syslog) CapacityTraits() capacity.Traits {
	traits := s.raiser().CapacityTraits()
	traits.Title = "Syslog over " + traits.Title
	return traits
}
