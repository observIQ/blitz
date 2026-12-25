package config

import (
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/generator/logtypes"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
)

// Override is a configuration override
type Override struct {
	// Field is the config field to override
	Field string
	// Flag is the flag that will override the field
	Flag string
	// Env is the environment variable that will override the field
	Env string
	// Usage is the usage for the override
	Usage string
	// Default is the default value for the override
	Default any
	// Deprecated, when set, hides the flag and prints this message when it
	// is used, while keeping it bound for a deprecation window.
	Deprecated string
}

// NewOverride creates a new override
func NewOverride(field, usage string, def any) *Override {
	return &Override{
		Field:   field,
		Flag:    createFlagName(field),
		Env:     createEnvName(field),
		Usage:   usage,
		Default: def,
	}
}

// Bind binds the override to the viper instance
func (o *Override) Bind(flags *pflag.FlagSet) error {
	flag := o.createFlag(flags)
	if o.Deprecated != "" {
		if err := flags.MarkDeprecated(o.Flag, o.Deprecated); err != nil {
			// Safety net: it fails only for an unknown flag or empty message,
			// and the flag was just created with a non-empty one.
			return err
		}
	}
	if err := bindFlag(o.Field, flag); err != nil {
		return err
	}
	if err := viper.BindEnv(o.Field, o.Env); err != nil {
		return err
	}
	return nil
}

// bindFlag binds flag to the viper key.
func bindFlag(key string, flag *pflag.Flag) error {
	if flag.Value.Type() == "int64" {
		return viper.BindFlagValue(key, int64FlagValue{flag})
	}
	return viper.BindPFlag(key, flag)
}

// int64FlagValue hands viper an int64 flag as its text. viper converts a flag
// it knows to be an integer through int, which turns a value wider than 32
// bits into 0 on 32-bit builds. Decoding the text keeps all 64 bits.
type int64FlagValue struct{ flag *pflag.Flag }

func (f int64FlagValue) HasChanged() bool    { return f.flag.Changed }
func (f int64FlagValue) Name() string        { return f.flag.Name }
func (f int64FlagValue) ValueString() string { return f.flag.Value.String() }
func (f int64FlagValue) ValueType() string   { return "string" }

// createFlag creates a flag for the override
func (o *Override) createFlag(flags *pflag.FlagSet) *pflag.Flag {
	// Set the default value into Viper; flags act only as overrides. Every
	// field gets its default, including one that shares an existing flag
	// (the flattened TLS keys), or it would read the flag's zero value.
	viper.SetDefault(o.Field, o.Default)
	if exitingFlag := flags.Lookup(o.Flag); exitingFlag != nil {
		return exitingFlag
	}

	switch o.Default.(type) {
	case string:
		_ = flags.String(o.Flag, "", o.Usage)
	case []string:
		_ = flags.StringSlice(o.Flag, []string{}, o.Usage)
	case LogLevel:
		_ = flags.String(o.Flag, "", o.Usage)
	case int:
		_ = flags.Int(o.Flag, 0, o.Usage)
	case int64, *int64:
		_ = flags.Int64(o.Flag, 0, o.Usage)
	case time.Duration:
		_ = flags.Duration(o.Flag, 0, o.Usage)
	case bool:
		_ = flags.Bool(o.Flag, false, o.Usage)
	default:
		_ = flags.String(o.Flag, "", o.Usage)
	}

	return flags.Lookup(o.Flag)
}

// Choices returns the "One of: a|b" or "One or more of: a|b" values in o's
// usage text, the list --help prints, or nil. The list ends at the first
// space, so a note after it is not a value.
func (o Override) Choices() []string {
	_, list, ok := strings.Cut(o.Usage, "One of: ")
	if !ok {
		_, list, ok = strings.Cut(o.Usage, "One or more of: ")
	}
	if !ok {
		return nil
	}
	list, _, _ = strings.Cut(list, " ")
	return strings.Split(list, "|")
}

// createFlagName creates a flag name from a field
func createFlagName(field string) string {
	updatedField := strings.ReplaceAll(field, ".", "-")
	return strings.ToLower(updatedField)
}

// createEnvName creates an environment variable name from a field
func createEnvName(field string) string {
	updatedField := strings.ReplaceAll(field, ".", "_")
	updatedField = strings.ReplaceAll(updatedField, "-", "_")
	updatedField = strings.ToUpper(updatedField)
	return "BLITZ_" + updatedField
}

// tcpTLSOverrides creates TCP TLS overrides that removes double tls-tls in flag name
func tcpTLSOverrides() []*Override {
	return []*Override{
		{
			Field:   "output.tcp.enableTLS",
			Flag:    "output-tcp-enable-tls",
			Env:     "BLITZ_OUTPUT_TCP_ENABLE_TLS",
			Usage:   "enable TLS for TCP connections",
			Default: false,
		},
		{
			Field:   "output.tcp.tls.cert",
			Flag:    "output-tcp-tls-cert",
			Env:     "BLITZ_OUTPUT_TCP_TLS_CERT",
			Usage:   "the path to the TLS certificate for TCP connections",
			Default: "",
		},
		{
			Field:   "output.tcp.tls.key",
			Flag:    "output-tcp-tls-key",
			Env:     "BLITZ_OUTPUT_TCP_TLS_KEY",
			Usage:   "the path to the TLS private key for TCP connections",
			Default: "",
		},
		{
			Field:   "output.tcp.tls.ca",
			Flag:    "output-tcp-tls-ca",
			Env:     "BLITZ_OUTPUT_TCP_TLS_CA",
			Usage:   "the path to the TLS CA files. Optional, if not provided the host's root CA set will be used",
			Default: []string{},
		},
		{
			Field:   "output.tcp.tls.skipVerify",
			Flag:    "output-tcp-tls-skip-verify",
			Env:     "BLITZ_OUTPUT_TCP_TLS_SKIP_VERIFY",
			Usage:   "whether to skip TLS verification for TCP connections",
			Default: false,
		},
		{
			Field:   "output.tcp.tls.minVersion",
			Flag:    "output-tcp-tls-min-version",
			Env:     "BLITZ_OUTPUT_TCP_TLS_MIN_VERSION",
			Usage:   "the minimum TLS version to use for TCP connections. One of: 1.2|1.3",
			Default: "1.2",
		},
	}
}

// otlpGrpcTLSOverrides creates OTLP gRPC TLS overrides
func otlpGrpcTLSOverrides() []*Override {
	return []*Override{
		{
			Field:   "output.otlp-grpc.enableTLS",
			Flag:    "output-otlp-grpc-enable-tls",
			Env:     "BLITZ_OUTPUT_OTLP_GRPC_ENABLE_TLS",
			Usage:   "enable TLS for OTLP gRPC connections",
			Default: false,
		},
		{
			Field:   "output.otlp-grpc.tls.insecure",
			Flag:    "otlp-grpc-tls-insecure",
			Env:     "BLITZ_OUTPUT_OTLP_GRPC_TLS_INSECURE",
			Usage:   "turn TLS off for OTLP gRPC connections, an error together with enableTLS. To skip only the certificate check, use skipVerify",
			Default: false,
		},
		// Also bind flattened keys for inline TLS fields, using the same flags
		{
			Field:   "output.otlp-grpc.insecure",
			Flag:    "otlp-grpc-tls-insecure",
			Env:     "BLITZ_OUTPUT_OTLP_GRPC_TLS_INSECURE",
			Usage:   "turn TLS off for OTLP gRPC connections, an error together with enableTLS. To skip only the certificate check, use skipVerify",
			Default: false,
		},
		{
			Field:   "output.otlp-grpc.tls.cert",
			Flag:    "otlp-grpc-tls-cert",
			Env:     "BLITZ_OUTPUT_OTLP_GRPC_TLS_CERT",
			Usage:   "the path to the TLS certificate for OTLP gRPC connections",
			Default: "",
		},
		{
			Field:   "output.otlp-grpc.cert",
			Flag:    "otlp-grpc-tls-cert",
			Env:     "BLITZ_OUTPUT_OTLP_GRPC_TLS_CERT",
			Usage:   "the path to the TLS certificate for OTLP gRPC connections",
			Default: "",
		},
		{
			Field:   "output.otlp-grpc.tls.key",
			Flag:    "otlp-grpc-tls-key",
			Env:     "BLITZ_OUTPUT_OTLP_GRPC_TLS_KEY",
			Usage:   "the path to the TLS private key for OTLP gRPC connections",
			Default: "",
		},
		{
			Field:   "output.otlp-grpc.key",
			Flag:    "otlp-grpc-tls-key",
			Env:     "BLITZ_OUTPUT_OTLP_GRPC_TLS_KEY",
			Usage:   "the path to the TLS private key for OTLP gRPC connections",
			Default: "",
		},
		{
			Field:   "output.otlp-grpc.tls.ca",
			Flag:    "otlp-grpc-tls-ca",
			Env:     "BLITZ_OUTPUT_OTLP_GRPC_TLS_CA",
			Usage:   "the path to the TLS CA files. Optional, if not provided the host's root CA set will be used",
			Default: []string{},
		},
		{
			Field:   "output.otlp-grpc.ca",
			Flag:    "otlp-grpc-tls-ca",
			Env:     "BLITZ_OUTPUT_OTLP_GRPC_TLS_CA",
			Usage:   "the path to the TLS CA files. Optional, if not provided the host's root CA set will be used",
			Default: []string{},
		},
		{
			Field:   "output.otlp-grpc.tls.skipVerify",
			Flag:    "otlp-grpc-tls-skip-verify",
			Env:     "BLITZ_OUTPUT_OTLP_GRPC_TLS_SKIP_VERIFY",
			Usage:   "whether to skip TLS verification for OTLP gRPC connections",
			Default: false,
		},
		{
			Field:   "output.otlp-grpc.skipVerify",
			Flag:    "otlp-grpc-tls-skip-verify",
			Env:     "BLITZ_OUTPUT_OTLP_GRPC_TLS_SKIP_VERIFY",
			Usage:   "whether to skip TLS verification for OTLP gRPC connections",
			Default: false,
		},
		{
			Field:   "output.otlp-grpc.tls.minVersion",
			Flag:    "otlp-grpc-tls-min-version",
			Env:     "BLITZ_OUTPUT_OTLP_GRPC_TLS_MIN_VERSION",
			Usage:   "the minimum TLS version to use for OTLP gRPC connections. One of: 1.2|1.3",
			Default: "1.2",
		},
		{
			Field:   "output.otlp-grpc.minVersion",
			Flag:    "otlp-grpc-tls-min-version",
			Env:     "BLITZ_OUTPUT_OTLP_GRPC_TLS_MIN_VERSION",
			Usage:   "the minimum TLS version to use for OTLP gRPC connections. One of: 1.2|1.3",
			Default: "1.2",
		},
	}
}

// DefaultOverrides returns all overrides for the application
func DefaultOverrides() []*Override {
	overrides := []*Override{
		NewOverride("logging.type", "output of the log. One of: stdout|file", LoggingTypeStdout),
		NewOverride("logging.level", "log level to use. One of: debug|info|warn|error", LogLevelInfo),
		NewOverride("logging.file.path", "file path for file logging", DefaultLoggingFilePath),
		NewOverride("logging.file.rotation.maxSizeMB", "logging file rotation: maximum size in MB before rotation", DefaultFileRotationMaxSizeMB),
		NewOverride("logging.file.rotation.maxBackups", "logging file rotation: maximum number of backups to retain", DefaultFileRotationMaxBackups),
		NewOverride("logging.file.rotation.maxAgeDays", "logging file rotation: maximum age in days to retain backups", DefaultFileRotationMaxAgeDays),
		NewOverride("logging.file.rotation.compress", "logging file rotation: compress rotated files", true),
		NewOverride("logging.file.rotation.localTime", "logging file rotation: use local time for backup timestamps", false),
		NewOverride("metrics.port", "HTTP port for the metrics endpoint", DefaultMetricsPort),
		NewOverride("generator.count", "total number of records to deliver (0 = unlimited)", 0),
		NewOverride("onFinish", "behavior when finite generation completes. One of: exit|idle", "exit"),
		NewOverride("generator.type", "generator type. One of: nop|json|winevt|wel|palo-alto|apache-common|apache-combined|apache-error|nginx|postgres|kubernetes|filegen|okta|hostmetrics|hardware|traces|fix|flow|f5", GeneratorTypeNop),
		NewOverride("generator.json.workers", "number of JSON generator workers", 1),
		NewOverride("generator.json.rate", "rate at which logs are generated per worker", 1*time.Second),
		NewOverride("generator.json.type", "type of log to generate. One of: default|pii", logtypes.LogTypeDefault),
		NewOverride("generator.winevt.workers", "number of winevt generator workers", 1),
		NewOverride("generator.winevt.rate", "rate at which winevt logs are generated per worker", 1*time.Second),
		NewOverride("generator.palo-alto.workers", "number of palo-alto generator workers", 1),
		NewOverride("generator.palo-alto.rate", "rate at which palo-alto logs are generated per worker", 1*time.Second),
		NewOverride("generator.apache-common.workers", "number of Apache Common generator workers", 1),
		NewOverride("generator.apache-common.rate", "rate at which Apache Common logs are generated per worker", 1*time.Second),
		NewOverride("generator.apache-combined.workers", "number of Apache Combined generator workers", 1),
		NewOverride("generator.apache-combined.rate", "rate at which Apache Combined logs are generated per worker", 1*time.Second),
		NewOverride("generator.apache-error.workers", "number of Apache Error generator workers", 1),
		NewOverride("generator.apache-error.rate", "rate at which Apache Error logs are generated per worker", 1*time.Second),
		NewOverride("generator.nginx.workers", "number of NGINX generator workers", 1),
		NewOverride("generator.nginx.rate", "rate at which NGINX logs are generated per worker", 1*time.Second),
		NewOverride("generator.postgres.workers", "number of PostgreSQL generator workers", 1),
		NewOverride("generator.postgres.rate", "rate at which PostgreSQL logs are generated per worker", 1*time.Second),
		NewOverride("generator.kubernetes.workers", "number of Kubernetes generator workers", 1),
		NewOverride("generator.kubernetes.rate", "rate at which Kubernetes logs are generated per worker", 1*time.Second),
		NewOverride("generator.kubernetes.format", "container log format. One of: cri-o", KubernetesFormatCRIO),
		NewOverride("generator.filegen.workers", "number of File generator workers", 1),
		NewOverride("generator.filegen.rate", "rate at which File logs are generated per worker", 1*time.Second),
		NewOverride("generator.filegen.source", "file path, directory path, or glob pattern (auto-detected)", ""),
		NewOverride("generator.filegen.cache-enabled", "enable in-memory file caching", true),
		NewOverride("generator.filegen.cache-ttl", "file cache time-to-live (0 = never expire)", time.Duration(0)),
		NewOverride("generator.filegen.mode", "File generator mode. One of: random|replay (replay emits every line once, in order)", FileModeRandom),
		NewOverride("generator.filegen.seed", "File generator random-mode RNG seed (negative = random per run; 0+ = deterministic)", int64(-1)),
		NewOverride("generator.okta.workers", "number of Okta generator workers", 1),
		NewOverride("generator.okta.rate", "rate at which Okta logs are generated per worker", 1*time.Second),
		// Removed setting kept bound for the deprecation window; see LogRemovedSettings.
		&Override{
			Field:      "generator.hostmetrics.workers",
			Flag:       createFlagName("generator.hostmetrics.workers"),
			Env:        createEnvName("generator.hostmetrics.workers"),
			Usage:      "removed: ignored, use --generator-hostmetrics-rate",
			Default:    0,
			Deprecated: HostMetricsWorkersRemoved,
		},
		NewOverride("generator.hostmetrics.rate", "scrape interval for host metrics generation", 1*time.Second),
		NewOverride("generator.hostmetrics.os", "simulated operating system. One of: linux|windows|macos|esxi|xen-dom0|nutanix-ahv|openstack-kvm|aix|solaris|freebsd|openbsd (aliases: darwin, vmware, vmware-esxi, xen, ahv, kvm)", "linux"),
		NewOverride("generator.hostmetrics.hostname", "simulated hostname (empty = use the environment host's hostname)", ""),
		NewOverride("generator.hostmetrics.scrapers", "scrapers to enable (empty = all but process). One or more of: cpu|memory|disk|network|filesystem|load|paging|processes|process", []string{}),
		NewOverride("generator.hostmetrics.seed", "host metrics RNG seed (negative = random per run; 0+ = deterministic)", int64(-1)),
		NewOverride("generator.hardware.rate", "scrape interval for hardware metrics generation", 1*time.Second),
		NewOverride("generator.hardware.kind", "kind of machine whose hardware is reported. One of: system|storage_system|network_system|object_store|backup_appliance|hci_node|mainframe|edge_gateway", string(datagen.KindSystem)),
		NewOverride("generator.traces.workers", "number of traces generator workers", 1),
		NewOverride("generator.traces.rate", "rate at which traces are generated per worker", 1*time.Second),
		NewOverride("generator.traces.seed", "traces RNG seed (negative = random per run; 0+ = deterministic)", int64(-1)),
		NewOverride("generator.flow.workers", "number of flow generator workers", 1),
		NewOverride("generator.flow.rate", "rate at which flow records are generated per worker", 1*time.Second),
		NewOverride("generator.flow.scenario", "flow traffic-shape preset. One of: default|wan-edge|datacenter|ddos-target", DefaultFlowScenario),
		NewOverride("generator.flow.exporterVendor", "vendor of the exporting routing device. One of: cisco|arista|juniper|f5|palo-alto|fortinet (empty = any)", ""),
		NewOverride("generator.flow.seed", "flow generator RNG seed (negative randomizes)", DefaultFlowSeed),
		NewOverride("generator.wel.workers", "number of WEL generator workers", 1),
		NewOverride("generator.wel.rate", "rate at which WEL events are generated per worker", 1*time.Second),
		NewOverride("generator.wel.channels", "WEL channels to generate events for (empty = all)", []string{}),
		NewOverride("generator.wel.computer", "computer name for WEL events (empty = use the environment host's hostname)", ""),
		NewOverride("generator.wel.domain", "DNS domain the WEL host is joined to, e.g. contoso.local (WORKGROUP = no domain; empty = the environment host's)", ""),
		NewOverride("generator.wel.role", "WEL machine role. One of: workstation|member|dc (empty = follow the environment host)", ""),
		NewOverride("generator.wel.manageEventSources", "auto-register/deregister WEL event sources (requires admin)", false),
		// The generator.fix.* defaults mirror fix.DefaultConfig();
		// TestOverrideDefaults keeps them in step.
		NewOverride("generator.fix.workers", "number of FIX generator workers", 1),
		NewOverride("generator.fix.rate", "rate at which FIX messages are generated per worker", time.Second),
		NewOverride("generator.fix.version", "FIX protocol version. One of: 4.2|4.4|5.0sp2", "FIX.4.4"),
		NewOverride("generator.fix.senderCompID", "base FIX SenderCompID (tag 49); worker index is appended", "BLITZ"),
		NewOverride("generator.fix.targetCompID", "FIX TargetCompID (tag 56)", "VENUE"),
		NewOverride("generator.fix.enabledCategories", "FIX asset categories to emit (empty = all)", []string{}),
		NewOverride("generator.fix.seed", "FIX RNG seed (negative = random per run; 0+ = deterministic)", int64(-1)),
		// The generator.f5.* defaults mirror f5.DefaultConfig();
		// TestF5OverrideDefaultsMatchGenerator keeps them in step.
		NewOverride("generator.f5.workers", "number of F5 generator workers", 1),
		NewOverride("generator.f5.rate", "rate at which F5 logs are generated per worker", time.Second),
		NewOverride("generator.f5.hostname", "BIG-IP unit hostname (empty = environment F5 device, else bigip1)", ""),
		NewOverride("generator.f5.seed", "F5 RNG seed (negative = random per run, 0+ = deterministic)", int64(-1)),
		NewOverride("generator.f5.enabledProducts", "F5 products to emit (empty = all). One or more of: asm|afm|apm|dns|audit|nginx-plus|nginx-app-protect|irules|f5os", []string{}),
		NewOverride("output.type", "output type. One of: nop|stdout|tcp|udp|syslog|otlp-grpc|file|hec|flow|prometheus-remote-write|prometheus-scrape|sse", OutputTypeNop),
		NewOverride("output.stdout.flushInterval", "stdout output flush interval", DefaultStdoutFlushInterval),
		NewOverride("output.udp.host", "UDP output target host", ""),
		NewOverride("output.udp.port", "UDP output target port", 0),
		NewOverride("output.udp.workers", "number of UDP output workers", 1),
		NewOverride("output.tcp.host", "TCP output target host", ""),
		NewOverride("output.tcp.port", "TCP output target port", 0),
		NewOverride("output.tcp.workers", "number of TCP output workers", 1),
		NewOverride("output.syslog.host", "Syslog output target host", ""),
		NewOverride("output.syslog.port", "Syslog output target port", 0),
		NewOverride("output.syslog.transport", "Syslog transport. One of: tcp|udp", "udp"),
		NewOverride("output.syslog.rfc", "Syslog RFC format. One of: 3164|5424", "5424"),
		NewOverride("output.syslog.workers", "number of Syslog output workers", 1),
		NewOverride("output.syslog.facility", "Syslog facility (0-23)", 1),
		NewOverride("output.syslog.appName", "Syslog app name", "blitz"),
		NewOverride("output.syslog.hostname", "Syslog hostname (empty = each record's host.name)", ""),
		NewOverride("output.syslog.procId", "Syslog process id", ""),
		NewOverride("output.syslog.msgId", "Syslog message id", ""),
		NewOverride("output.syslog.maxDatagramBytes", "Syslog UDP max datagram size (bytes). If <=0, no truncation", 0),
		NewOverride("output.file.path", "File output destination path", ""),
		NewOverride("output.file.workers", "number of File output workers", DefaultFileWorkers),
		NewOverride("output.file.rotation.maxSizeMB", "File output rotation: maximum size in MB before rotation", DefaultFileRotationMaxSizeMB),
		NewOverride("output.file.rotation.maxBackups", "File output rotation: maximum number of backups to retain", DefaultFileRotationMaxBackups),
		NewOverride("output.file.rotation.maxAgeDays", "File output rotation: maximum age in days to retain backups", DefaultFileRotationMaxAgeDays),
		NewOverride("output.file.rotation.compress", "File output rotation: compress rotated files", true),
		NewOverride("output.file.rotation.localTime", "File output rotation: use local time for backup timestamps", false),
		NewOverride("output.otlp-grpc.host", "OTLP gRPC output target host", DefaultOTLPGrpcHost),
		NewOverride("output.otlp-grpc.port", "OTLP gRPC output target port", DefaultOTLPGrpcPort),
		NewOverride("output.otlp-grpc.workers", "number of OTLP gRPC output workers", DefaultOTLPGrpcWorkers),
		NewOverride("output.otlp-grpc.batchTimeout", "OTLP gRPC output batch timeout", DefaultOTLPGrpcBatchTimeout),
		NewOverride("output.otlp-grpc.requestTimeout", "timeout for each OTLP gRPC export call", DefaultOTLPGrpcRequestTimeout),
		NewOverride("output.otlp-grpc.maxQueueSize", "OTLP gRPC output maximum queue size", DefaultOTLPGrpcMaxQueueSize),
		NewOverride("output.otlp-grpc.maxExportBatchSize", "OTLP gRPC output maximum export batch size", DefaultOTLPGrpcMaxExportBatchSize),
		NewOverride("output.hec.host", "HEC output target host", ""),
		NewOverride("output.hec.port", "HEC output target port", DefaultHECPort),
		NewOverride("output.hec.token", "HEC output authentication token", ""),
		NewOverride("output.hec.workers", "number of HEC output workers", DefaultHECWorkers),
		NewOverride("output.hec.batchSize", "HEC output maximum events per batch", DefaultHECBatchSize),
		NewOverride("output.hec.batchTimeout", "HEC output batch flush timeout", DefaultHECBatchTimeout),
		NewOverride("output.hec.eventFormat", "HEC output event format. One of: raw|parsed", DefaultHECEventFormat),
		NewOverride("output.hec.enableAck", "enable Splunk indexer acknowledgement", DefaultHECEnableACK),
		NewOverride("output.hec.ackPollInterval", "HEC ACK poll interval", DefaultHECACKPollInterval),
		NewOverride("output.hec.ackTimeout", "HEC ACK timeout before resend", DefaultHECACKTimeout),
		NewOverride("output.hec.maxRetries", "HEC maximum resend attempts per batch", DefaultHECMaxRetries),
		NewOverride("output.hec.source", "HEC event source metadata", DefaultHECSource),
		NewOverride("output.hec.sourceType", "sourcetype of every HEC event (empty = that of its log)", DefaultHECSourceType),
		NewOverride("output.hec.index", "HEC target index (empty = token default)", ""),
		NewOverride("output.hec.compression", "HEC request compression. One of: none|gzip", DefaultHECCompression),
		NewOverride("output.hec.maxContentLength", "HEC maximum request size in bytes, after compression (0 = no limit)", 0),
		NewOverride("output.flow.host", "flow collector host", DefaultFlowOutputHost),
		NewOverride("output.flow.port", "flow collector UDP port", DefaultFlowOutputPort),
		NewOverride("output.flow.protocol", "flow wire format. One of: netflow-v5|netflow-v9|ipfix|sflow", DefaultFlowProtocol),
		NewOverride("output.flow.vendor", "optional flow vendor flavor. One of: jflow|netstream|cflowd|appflow|rflow", ""),
		NewOverride("output.flow.agentIP", "sFlow exporter agent IP (sflow only; empty = each record's exporter)", ""),
		NewOverride("output.prometheus-remote-write.endpoint", "Prometheus remote-write endpoint URL", ""),
		NewOverride("output.prometheus-remote-write.version", "Prometheus remote-write protocol version. One of: 1.0|2.0", DefaultPromRWVersion),
		NewOverride("output.prometheus-remote-write.batchSize", "Prometheus remote-write series per batch before flush", DefaultPromRWBatchSize),
		NewOverride("output.prometheus-remote-write.batchTimeout", "Prometheus remote-write partial-batch flush timeout", DefaultPromRWBatchTimeout),
		NewOverride("output.prometheus-remote-write.maxBufferedSeries", "Prometheus remote-write series buffered before the oldest are dropped", DefaultPromRWMaxBufferedSeries),
		NewOverride("output.prometheus-remote-write.timeout", "Prometheus remote-write per-request HTTP timeout", DefaultPromRWTimeout),
		NewOverride("output.prometheus-scrape.listenAddress", "Prometheus scrape endpoint listen address (host:port)", DefaultPromScrapeListenAddress),
		NewOverride("output.prometheus-scrape.metricsPath", "Prometheus scrape endpoint metrics path", DefaultPromScrapeMetricsPath),
		NewOverride("output.prometheus-scrape.emitTimestamps", "append per-sample millisecond timestamps to the exposition", false),
		NewOverride("output.prometheus-scrape.metricExpiration", "drop a series not updated within this duration (0 keeps forever)", DefaultPromScrapeMetricExpiration),
		NewOverride("output.sse.listenAddress", "address of the server for Server-Sent Events (host:port)", DefaultSSEListenAddress),
		NewOverride("output.sse.path", "path of the event stream", DefaultSSEPath),
		NewOverride("telemetry.traces.otlpEndpoint", "OTLP gRPC endpoint (host:port) for exporting blitz's own spans (empty = disabled)", ""),
		NewOverride("telemetry.traces.insecure", "send blitz's own spans over plaintext gRPC (no TLS)", false),
		NewOverride("telemetry.traces.perBatchSpans", "enable higher-volume per-emit-cycle spans (off by default)", false),
		NewOverride("telemetry.logs.otlpEndpoint", "OTLP gRPC endpoint (host:port) for exporting blitz's own logs (empty = disabled)", ""),
		NewOverride("telemetry.logs.insecure", "send blitz's own logs over plaintext gRPC (no TLS)", false),
	}

	overrides = append(overrides, environmentSeedOverrides()...)
	overrides = append(overrides, environmentDomainOverrides()...)
	overrides = append(overrides, environmentChangeOverrides()...)
	overrides = append(overrides, environmentFailureOverrides()...)
	overrides = append(overrides, tcpTLSOverrides()...)
	overrides = append(overrides, syslogTLSOverrides()...)
	overrides = append(overrides, otlpGrpcTLSOverrides()...)
	overrides = append(overrides, hecTLSOverrides()...)
	overrides = append(overrides, coordinationOverrides()...)
	overrides = append(overrides, controlOverrides()...)
	return overrides
}

// environmentSeedOverrides creates one override per EnvironmentSeedConfig key,
// so a new seed type gets its flag and environment variable from its field.
func environmentSeedOverrides() []*Override {
	t := reflect.TypeFor[EnvironmentSeedConfig]()
	overrides := make([]*Override, 0, t.NumField())
	for i := range t.NumField() {
		key, _, _ := strings.Cut(t.Field(i).Tag.Get("mapstructure"), ",")
		usage := "shared environment seed (negative = random per run; 0+ = deterministic)"
		if key != "shared" {
			usage = fmt.Sprintf("environment %s seed (negative = use the shared seed; 0+ = deterministic)",
				strings.ReplaceAll(key, "_", " "))
		}
		// A nil default leaves an unset key nil; 0 is a real seed.
		o := NewOverride("environment.seed_config."+key, usage, (*int64)(nil))
		o.Flag = strings.ReplaceAll(o.Flag, "_", "-")
		overrides = append(overrides, o)
	}
	return overrides
}

// environmentDomainOverrides creates the overrides for the domain.
func environmentDomainOverrides() []*Override {
	types := make([]string, 0, len(datagen.DomainTypes()))
	for _, t := range datagen.DomainTypes() {
		types = append(types, string(t))
	}
	overrides := []*Override{
		NewOverride("environment.domain_name", "DNS name of the domain that the simulated machines are in, which also asks for one", ""),
		NewOverride("environment.domain_type", "software of the domain controllers, which also asks for a domain (default "+types[0]+"). One of: "+strings.Join(types, "|"), ""),
	}
	for _, o := range overrides {
		o.Flag = strings.ReplaceAll(o.Flag, "_", "-")
	}
	return overrides
}

// environmentChangeOverrides creates the overrides for the change events and the
// traffic.
func environmentChangeOverrides() []*Override {
	overrides := []*Override{
		NewOverride("environment.traffic.enabled", "let the generators show the traffic between the simulated machines", false),
		NewOverride("environment.change_events.enabled", "simulate deploys, patches, incidents and other changes during the run", false),
		NewOverride("environment.change_events.duration", "time in which all change events happen, from the start on (0 = 10m)", time.Duration(0)),
		NewOverride("environment.change_events.period", "time that the change events would take in a real fleet (0 = 720h, or the duration when that is longer)", time.Duration(0)),
	}
	for _, o := range overrides {
		o.Flag = strings.ReplaceAll(o.Flag, "_", "-")
	}
	return overrides
}

// environmentFailureOverrides creates the overrides for the failures.
func environmentFailureOverrides() []*Override {
	return []*Override{
		NewOverride("environment.failures.enabled", "simulate failures of machines, programs, the network and the power during the run, in the duration of the change events", false),
		NewOverride("environment.failures.count", "number of failures, without what fails in turn (0 = 4)", 0),
	}
}

// hecTLSOverrides creates HEC TLS overrides
func hecTLSOverrides() []*Override {
	return []*Override{
		{
			Field:   "output.hec.enableTLS",
			Flag:    "output-hec-enable-tls",
			Env:     "BLITZ_OUTPUT_HEC_ENABLE_TLS",
			Usage:   "enable TLS for HEC connections",
			Default: DefaultHECEnableTLS,
		},
		{
			Field:   "output.hec.tls.cert",
			Flag:    "output-hec-tls-cert",
			Env:     "BLITZ_OUTPUT_HEC_TLS_CERT",
			Usage:   "the path to the TLS certificate for HEC connections",
			Default: "",
		},
		{
			Field:   "output.hec.tls.key",
			Flag:    "output-hec-tls-key",
			Env:     "BLITZ_OUTPUT_HEC_TLS_KEY",
			Usage:   "the path to the TLS private key for HEC connections",
			Default: "",
		},
		{
			Field:   "output.hec.tls.ca",
			Flag:    "output-hec-tls-ca",
			Env:     "BLITZ_OUTPUT_HEC_TLS_CA",
			Usage:   "the path to the TLS CA files for HEC connections",
			Default: []string{},
		},
		{
			Field:   "output.hec.tls.skipVerify",
			Flag:    "output-hec-tls-skip-verify",
			Env:     "BLITZ_OUTPUT_HEC_TLS_SKIP_VERIFY",
			Usage:   "whether to skip TLS verification for HEC connections",
			Default: false,
		},
		{
			Field:   "output.hec.tls.minVersion",
			Flag:    "output-hec-tls-min-version",
			Env:     "BLITZ_OUTPUT_HEC_TLS_MIN_VERSION",
			Usage:   "the minimum TLS version to use for HEC connections. One of: 1.2|1.3",
			Default: "1.2",
		},
	}
}

// syslogTLSOverrides creates Syslog TLS overrides
func syslogTLSOverrides() []*Override {
	return []*Override{
		{
			Field:   "output.syslog.enableTLS",
			Flag:    "output-syslog-enable-tls",
			Env:     "BLITZ_OUTPUT_SYSLOG_ENABLE_TLS",
			Usage:   "enable TLS for Syslog connections (DTLS 1.2 with transport udp)",
			Default: false,
		},
		{
			Field:   "output.syslog.tls.cert",
			Flag:    "output-syslog-tls-cert",
			Env:     "BLITZ_OUTPUT_SYSLOG_TLS_CERT",
			Usage:   "the path to the TLS certificate for Syslog connections",
			Default: "",
		},
		{
			Field:   "output.syslog.tls.key",
			Flag:    "output-syslog-tls-key",
			Env:     "BLITZ_OUTPUT_SYSLOG_TLS_KEY",
			Usage:   "the path to the TLS private key for Syslog connections",
			Default: "",
		},
		{
			Field:   "output.syslog.tls.ca",
			Flag:    "output-syslog-tls-ca",
			Env:     "BLITZ_OUTPUT_SYSLOG_TLS_CA",
			Usage:   "the path to the TLS CA files for Syslog connections",
			Default: []string{},
		},
		{
			Field:   "output.syslog.tls.skipVerify",
			Flag:    "output-syslog-tls-skip-verify",
			Env:     "BLITZ_OUTPUT_SYSLOG_TLS_SKIP_VERIFY",
			Usage:   "whether to skip TLS verification for Syslog connections",
			Default: false,
		},
		{
			Field:   "output.syslog.tls.minVersion",
			Flag:    "output-syslog-tls-min-version",
			Env:     "BLITZ_OUTPUT_SYSLOG_TLS_MIN_VERSION",
			Usage:   "the minimum TLS version to use for Syslog connections. One of: 1.2|1.3 (transport udp: 1.2 only)",
			Default: "1.2",
		},
	}
}
