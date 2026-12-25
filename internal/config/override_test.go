package config

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	fixgen "github.com/observiq/blitz/generator/fix"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

// getTestOverrideFlagsArgs returns the flag arguments used in TestOverrideFlags.
// This function extracts the flags so they can be validated for coverage.
func getTestOverrideFlagsArgs() []string {
	return []string{
		"--logging-type", "stdout",
		"--logging-level", "warn",
		"--logging-file-path", "/test/logging/path.log",
		"--logging-file-rotation-maxsizemb", "50",
		"--logging-file-rotation-maxbackups", "5",
		"--logging-file-rotation-maxagedays", "10",
		"--logging-file-rotation-compress=false",
		"--logging-file-rotation-localtime=true",
		"--generator-count", "500",
		"--onfinish", "idle",
		"--coordination-servers", "nats://flag-a:4222,nats://flag-b:4222",
		"--coordination-simulation", "flag-sim",
		"--coordination-instance", "flag-a",
		"--coordination-environmentprovider", "flag-b",
		"--coordination-partitions", "flag-a,flag-b",
		"--coordination-heartbeatinterval", "3s",
		"--coordination-membertimeout", "15s",
		"--coordination-starttimeout", "45s",
		"--coordination-username", "flag-user",
		"--coordination-password", "flag-pass",
		"--coordination-token", "flag-token",
		"--coordination-credentialsfile", "/flag/a.creds",
		"--coordination-enable-tls=true",
		"--coordination-tls-cert", "/flag/cert.pem",
		"--coordination-tls-key", "/flag/key.pem",
		"--control-enabled",
		"--control-transport", "https",
		"--control-socket", "/flag/control.sock",
		"--control-address", "flag:9181",
		"--control-token-file", "/flag/token",
		"--control-tls-cert", "/flag/control.pem",
		"--control-tls-key", "/flag/control-key.pem",
		"--coordination-tls-ca", "/flag/ca.pem",
		"--coordination-tls-skip-verify=true",
		"--coordination-tls-min-version", "1.3",
		"--generator-type", "json",
		"--generator-json-workers", "5",
		"--generator-json-rate", "500ms",
		"--generator-json-type", "pii",
		"--generator-winevt-workers", "4",
		"--generator-winevt-rate", "200ms",
		"--generator-palo-alto-workers", "6",
		"--generator-palo-alto-rate", "750ms",
		"--generator-apache-common-workers", "8",
		"--generator-apache-common-rate", "300ms",
		"--generator-apache-combined-workers", "10",
		"--generator-apache-combined-rate", "150ms",
		"--generator-apache-error-workers", "12",
		"--generator-apache-error-rate", "200ms",
		"--generator-nginx-workers", "14",
		"--generator-nginx-rate", "100ms",
		"--generator-postgres-workers", "16",
		"--generator-postgres-rate", "80ms",
		"--generator-kubernetes-workers", "18",
		"--generator-kubernetes-rate", "60ms",
		"--generator-kubernetes-format", "cri-o",
		"--generator-filegen-workers", "20",
		"--generator-filegen-rate", "50ms",
		"--generator-filegen-source", "/var/log",
		"--generator-filegen-cache-enabled=false",
		"--generator-filegen-cache-ttl", "0",
		"--generator-filegen-mode", "replay",
		"--generator-filegen-seed", "9",
		"--generator-okta-workers", "22",
		"--generator-okta-rate", "40ms",
		"--generator-hostmetrics-workers", "3",
		"--generator-hostmetrics-rate", "5s",
		"--generator-hostmetrics-os", "windows",
		"--generator-hostmetrics-hostname", "test-host",
		"--generator-hostmetrics-scrapers", "cpu,memory",
		"--generator-hostmetrics-seed", "0",
		"--generator-hardware-rate", "6s",
		"--generator-hardware-kind", "mainframe",
		"--generator-traces-workers", "2",
		"--generator-traces-rate", "500ms",
		"--generator-traces-seed=-11",
		"--generator-flow-workers", "3",
		"--generator-flow-rate", "250ms",
		"--generator-flow-scenario", "wan-edge",
		"--generator-flow-exportervendor", "juniper",
		"--generator-flow-seed", "7",
		"--generator-wel-workers", "3",
		"--generator-wel-rate", "500ms",
		"--generator-wel-channels", "Security,System",
		"--generator-wel-computer", "FLAG-PC",
		"--generator-wel-domain", "FLAGDOMAIN",
		"--generator-wel-role", "dc",
		"--generator-wel-manageeventsources=false",
		"--generator-fix-workers", "3",
		"--generator-fix-rate", "250ms",
		"--generator-fix-version", "5.0sp2",
		"--generator-fix-sendercompid", "FLAGSND",
		"--generator-fix-targetcompid", "FLAGTGT",
		"--generator-fix-enabledcategories", "equities,fx",
		"--generator-fix-seed=-5",
		"--generator-f5-workers", "4",
		"--generator-f5-rate", "250ms",
		"--generator-f5-hostname", "flag-bigip",
		"--generator-f5-seed", "42",
		"--generator-f5-enabledproducts", "afm,asm",
		"--output-type", "otlp-grpc",
		"--output-udp-host", "udp.example.com",
		"--output-udp-port", "1514",
		"--output-udp-workers", "2",
		"--output-tcp-host", "127.0.0.1",
		"--output-tcp-port", "9090",
		"--output-tcp-workers", "3",
		"--output-tcp-enable-tls", "true",
		"--output-tcp-tls-cert", "/path/to/cert.pem",
		"--output-tcp-tls-key", "/path/to/key.pem",
		"--output-tcp-tls-ca", "/path/to/ca1.pem,/path/to/ca2.pem",
		"--output-tcp-tls-skip-verify", "true",
		"--output-tcp-tls-min-version", "1.2",
		"--output-syslog-host", "syslog.example.com",
		"--output-syslog-port", "5514",
		"--output-syslog-transport", "tcp",
		"--output-syslog-rfc", "3164",
		"--output-syslog-workers", "4",
		"--output-syslog-facility", "3",
		"--output-syslog-appname", "myapp",
		"--output-syslog-hostname", "myhost",
		"--output-syslog-procid", "pid42",
		"--output-syslog-msgid", "msg42",
		"--output-syslog-maxdatagrambytes", "1400",
		"--output-syslog-enable-tls", "true",
		"--output-syslog-tls-cert", "/path/to/syslog_cert.pem",
		"--output-syslog-tls-key", "/path/to/syslog_key.pem",
		"--output-syslog-tls-ca", "/path/to/sys_ca1.pem,/path/to/sys_ca2.pem",
		"--output-syslog-tls-skip-verify", "true",
		"--output-syslog-tls-min-version", "1.3",
		"--output-file-path", "/tmp/blitz.log",
		"--output-file-workers", "2",
		"--output-file-rotation-maxsizemb", "50",
		"--output-file-rotation-maxbackups", "5",
		"--output-file-rotation-maxagedays", "10",
		"--output-file-rotation-compress", "true",
		"--output-file-rotation-localtime", "true",
		"--output-otlp-grpc-host", "collector.example.com",
		"--output-otlp-grpc-port", "4317",
		"--output-otlp-grpc-workers", "3",
		"--output-otlp-grpc-batchtimeout", "10s",
		"--output-otlp-grpc-requesttimeout", "15s",
		"--output-otlp-grpc-maxqueuesize", "4096",
		"--output-otlp-grpc-maxexportbatchsize", "1024",
		"--output-otlp-grpc-enable-tls", "true",
		"--otlp-grpc-tls-insecure=false",
		"--otlp-grpc-tls-cert", "/path/to/otlp_cert.pem",
		"--otlp-grpc-tls-key", "/path/to/otlp_key.pem",
		"--otlp-grpc-tls-ca", "/path/to/otlp_ca1.pem,/path/to/otlp_ca2.pem",
		"--otlp-grpc-tls-skip-verify=false",
		"--otlp-grpc-tls-min-version", "1.3",
		"--output-hec-host", "hec.example.com",
		"--output-hec-port", "8088",
		"--output-hec-token", "my-hec-token",
		"--output-hec-workers", "2",
		"--output-hec-batchsize", "50",
		"--output-hec-batchtimeout", "3s",
		"--output-hec-eventformat", "parsed",
		"--output-hec-enableack", "true",
		"--output-hec-ackpollinterval", "5s",
		"--output-hec-acktimeout", "2m",
		"--output-hec-maxretries", "5",
		"--output-hec-source", "myapp",
		"--output-hec-sourcetype", "mylog",
		"--output-hec-index", "main",
		"--output-hec-compression", "gzip",
		"--output-hec-maxcontentlength", "2097152",
		"--output-flow-host", "10.0.0.9",
		"--output-flow-port", "4739",
		"--output-flow-protocol", "ipfix",
		"--output-flow-vendor", "appflow",
		"--output-flow-agentip", "10.0.0.1",
		"--output-hec-enable-tls", "true",
		"--output-hec-tls-cert", "/path/to/hec_cert.pem",
		"--output-hec-tls-key", "/path/to/hec_key.pem",
		"--output-hec-tls-ca", "/path/to/hec_ca1.pem,/path/to/hec_ca2.pem",
		"--output-hec-tls-skip-verify", "true",
		"--output-hec-tls-min-version", "1.3",
		"--output-prometheus-remote-write-endpoint", "http://rw.example.com/api/v1/write",
		"--output-prometheus-remote-write-version", "2.0",
		"--output-prometheus-remote-write-batchsize", "250",
		"--output-prometheus-remote-write-batchtimeout", "10s",
		"--output-prometheus-remote-write-maxbufferedseries", "4000",
		"--output-prometheus-remote-write-timeout", "20s",
		"--output-prometheus-scrape-listenaddress", "127.0.0.1:19464",
		"--output-prometheus-scrape-metricspath", "/flagmetrics",
		"--output-prometheus-scrape-emittimestamps", "true",
		"--output-prometheus-scrape-metricexpiration", "7m",
		"--output-sse-listenaddress", "127.0.0.1:18080",
		"--output-sse-path", "/flagevents",
		"--output-stdout-flushinterval", "50ms",
		"--metrics-port", "8080",
		"--telemetry-traces-otlpendpoint", "traces.example:4317",
		"--telemetry-traces-insecure", "true",
		"--telemetry-traces-perbatchspans", "true",
		"--telemetry-logs-otlpendpoint", "logs.example:4317",
		"--telemetry-logs-insecure", "true",
		"--environment-seed-config-shared=4294967297",
		"--environment-seed-config-systems=0",
		"--environment-seed-config-users=-1",
		"--environment-seed-config-groups=3",
		"--environment-seed-config-services=4",
		"--environment-seed-config-applications=5",
		"--environment-seed-config-networks=6",
		"--environment-seed-config-domains=7",
		"--environment-seed-config-storage-systems=8",
		"--environment-seed-config-network-systems=9",
		"--environment-seed-config-machine-types=10",
		"--environment-seed-config-time=11",
		"--environment-seed-config-physical-locations=12",
		"--environment-seed-config-security=13",
		"--environment-seed-config-relationships=14",
		"--environment-seed-config-change-events=15",
		"--environment-seed-config-hardware=16",
		"--environment-seed-config-traffic=18",
		"--environment-traffic-enabled=true",
		"--environment-domain-name=corp.example.com",
		"--environment-domain-type=windows",
		"--environment-change-events-enabled=true",
		"--environment-change-events-duration=20m",
		"--environment-change-events-period=100h",
		"--environment-seed-config-failures=17",
		"--environment-failures-enabled=true",
		"--environment-failures-count=7",
	}
}

// getTestOverrideEnvs returns the environment variables used in TestOverrideEnvs.
// This function extracts the env vars so they can be validated for coverage.
func getTestOverrideEnvs() map[string]string {
	return map[string]string{
		"BLITZ_LOGGING_TYPE":                                     "stdout",
		"BLITZ_LOGGING_LEVEL":                                    "error",
		"BLITZ_LOGGING_FILE_PATH":                                "/env/logging/path.log",
		"BLITZ_LOGGING_FILE_ROTATION_MAXSIZEMB":                  "75",
		"BLITZ_LOGGING_FILE_ROTATION_MAXBACKUPS":                 "6",
		"BLITZ_LOGGING_FILE_ROTATION_MAXAGEDAYS":                 "20",
		"BLITZ_LOGGING_FILE_ROTATION_COMPRESS":                   "false",
		"BLITZ_LOGGING_FILE_ROTATION_LOCALTIME":                  "true",
		"BLITZ_GENERATOR_COUNT":                                  "1000",
		"BLITZ_ONFINISH":                                         "idle",
		"BLITZ_COORDINATION_SERVERS":                             "nats://env:4222",
		"BLITZ_COORDINATION_SIMULATION":                          "env-sim",
		"BLITZ_COORDINATION_INSTANCE":                            "env-a",
		"BLITZ_COORDINATION_ENVIRONMENTPROVIDER":                 "env-b",
		"BLITZ_COORDINATION_PARTITIONS":                          "env-a,env-b",
		"BLITZ_COORDINATION_HEARTBEATINTERVAL":                   "4s",
		"BLITZ_COORDINATION_MEMBERTIMEOUT":                       "20s",
		"BLITZ_COORDINATION_STARTTIMEOUT":                        "50s",
		"BLITZ_COORDINATION_USERNAME":                            "env-user",
		"BLITZ_COORDINATION_PASSWORD":                            "env-pass",
		"BLITZ_COORDINATION_TOKEN":                               "env-token",
		"BLITZ_COORDINATION_CREDENTIALSFILE":                     "/env/a.creds",
		"BLITZ_COORDINATION_ENABLE_TLS":                          "true",
		"BLITZ_COORDINATION_TLS_CERT":                            "/env/cert.pem",
		"BLITZ_COORDINATION_TLS_KEY":                             "/env/key.pem",
		"BLITZ_CONTROL_ENABLED":                                  "true",
		"BLITZ_CONTROL_TRANSPORT":                                "http",
		"BLITZ_CONTROL_SOCKET":                                   "/env/control.sock",
		"BLITZ_CONTROL_ADDRESS":                                  "env:9182",
		"BLITZ_CONTROL_TOKEN_FILE":                               "/env/token",
		"BLITZ_CONTROL_TLS_CERT":                                 "/env/control.pem",
		"BLITZ_CONTROL_TLS_KEY":                                  "/env/control-key.pem",
		"BLITZ_COORDINATION_TLS_CA":                              "/env/ca.pem",
		"BLITZ_COORDINATION_TLS_SKIP_VERIFY":                     "true",
		"BLITZ_COORDINATION_TLS_MIN_VERSION":                     "1.3",
		"BLITZ_GENERATOR_TYPE":                                   "winevt",
		"BLITZ_GENERATOR_JSON_WORKERS":                           "3",
		"BLITZ_GENERATOR_JSON_RATE":                              "250ms",
		"BLITZ_GENERATOR_JSON_TYPE":                              "default",
		"BLITZ_GENERATOR_WINEVT_WORKERS":                         "2",
		"BLITZ_GENERATOR_WINEVT_RATE":                            "750ms",
		"BLITZ_GENERATOR_PALO_ALTO_WORKERS":                      "7",
		"BLITZ_GENERATOR_PALO_ALTO_RATE":                         "150ms",
		"BLITZ_GENERATOR_APACHE_COMMON_WORKERS":                  "9",
		"BLITZ_GENERATOR_APACHE_COMMON_RATE":                     "450ms",
		"BLITZ_GENERATOR_APACHE_COMBINED_WORKERS":                "11",
		"BLITZ_GENERATOR_APACHE_COMBINED_RATE":                   "250ms",
		"BLITZ_GENERATOR_APACHE_ERROR_WORKERS":                   "13",
		"BLITZ_GENERATOR_APACHE_ERROR_RATE":                      "350ms",
		"BLITZ_GENERATOR_NGINX_WORKERS":                          "15",
		"BLITZ_GENERATOR_NGINX_RATE":                             "250ms",
		"BLITZ_GENERATOR_POSTGRES_WORKERS":                       "17",
		"BLITZ_GENERATOR_POSTGRES_RATE":                          "300ms",
		"BLITZ_GENERATOR_KUBERNETES_WORKERS":                     "19",
		"BLITZ_GENERATOR_KUBERNETES_RATE":                        "250ms",
		"BLITZ_GENERATOR_KUBERNETES_FORMAT":                      "cri-o",
		"BLITZ_GENERATOR_FILEGEN_WORKERS":                        "21",
		"BLITZ_GENERATOR_FILEGEN_RATE":                           "45ms",
		"BLITZ_GENERATOR_FILEGEN_SOURCE":                         "syslog_generic",
		"BLITZ_GENERATOR_FILEGEN_CACHE_ENABLED":                  "false",
		"BLITZ_GENERATOR_FILEGEN_CACHE_TTL":                      "0",
		"BLITZ_GENERATOR_FILEGEN_MODE":                           "replay",
		"BLITZ_GENERATOR_FILEGEN_SEED":                           "4",
		"BLITZ_GENERATOR_OKTA_WORKERS":                           "23",
		"BLITZ_GENERATOR_OKTA_RATE":                              "35ms",
		"BLITZ_GENERATOR_HOSTMETRICS_WORKERS":                    "4",
		"BLITZ_GENERATOR_HOSTMETRICS_RATE":                       "10s",
		"BLITZ_GENERATOR_HOSTMETRICS_OS":                         "linux",
		"BLITZ_GENERATOR_HOSTMETRICS_HOSTNAME":                   "env-host",
		"BLITZ_GENERATOR_HOSTMETRICS_SCRAPERS":                   "disk,network",
		"BLITZ_GENERATOR_HOSTMETRICS_SEED":                       "0",
		"BLITZ_GENERATOR_HARDWARE_RATE":                          "7s",
		"BLITZ_GENERATOR_HARDWARE_KIND":                          "hci_node",
		"BLITZ_GENERATOR_TRACES_WORKERS":                         "5",
		"BLITZ_GENERATOR_TRACES_RATE":                            "2s",
		"BLITZ_GENERATOR_TRACES_SEED":                            "-13",
		"BLITZ_GENERATOR_FLOW_WORKERS":                           "5",
		"BLITZ_GENERATOR_FLOW_RATE":                              "750ms",
		"BLITZ_GENERATOR_FLOW_SCENARIO":                          "datacenter",
		"BLITZ_GENERATOR_FLOW_SEED":                              "11",
		"BLITZ_GENERATOR_WEL_WORKERS":                            "3",
		"BLITZ_GENERATOR_WEL_RATE":                               "500ms",
		"BLITZ_GENERATOR_WEL_CHANNELS":                           "Security,System",
		"BLITZ_GENERATOR_WEL_COMPUTER":                           "ENV-PC",
		"BLITZ_GENERATOR_WEL_DOMAIN":                             "ENVDOMAIN",
		"BLITZ_GENERATOR_WEL_ROLE":                               "dc",
		"BLITZ_GENERATOR_WEL_MANAGEEVENTSOURCES":                 "false",
		"BLITZ_GENERATOR_FIX_WORKERS":                            "3",
		"BLITZ_GENERATOR_FIX_RATE":                               "750ms",
		"BLITZ_GENERATOR_FIX_VERSION":                            "4.2",
		"BLITZ_GENERATOR_FIX_SENDERCOMPID":                       "ENVSND",
		"BLITZ_GENERATOR_FIX_TARGETCOMPID":                       "ENVTGT",
		"BLITZ_GENERATOR_FIX_ENABLEDCATEGORIES":                  "futures,options",
		"BLITZ_GENERATOR_FIX_SEED":                               "-3",
		"BLITZ_OUTPUT_TYPE":                                      "file",
		"BLITZ_OUTPUT_UDP_HOST":                                  "udp.env.example",
		"BLITZ_OUTPUT_UDP_PORT":                                  "5514",
		"BLITZ_OUTPUT_UDP_WORKERS":                               "4",
		"BLITZ_OUTPUT_TCP_HOST":                                  "tcp.env.example",
		"BLITZ_OUTPUT_TCP_PORT":                                  "8081",
		"BLITZ_OUTPUT_TCP_WORKERS":                               "2",
		"BLITZ_OUTPUT_TCP_ENABLE_TLS":                            "true",
		"BLITZ_OUTPUT_TCP_TLS_CERT":                              "/env/cert.pem",
		"BLITZ_OUTPUT_TCP_TLS_KEY":                               "/env/key.pem",
		"BLITZ_OUTPUT_TCP_TLS_CA":                                "/env/ca1.pem,/env/ca2.pem",
		"BLITZ_OUTPUT_TCP_TLS_SKIP_VERIFY":                       "true",
		"BLITZ_OUTPUT_TCP_TLS_MIN_VERSION":                       "1.3",
		"BLITZ_OUTPUT_SYSLOG_HOST":                               "syslog.env.example",
		"BLITZ_OUTPUT_SYSLOG_PORT":                               "6514",
		"BLITZ_OUTPUT_SYSLOG_TRANSPORT":                          "tcp",
		"BLITZ_OUTPUT_SYSLOG_RFC":                                "5424",
		"BLITZ_OUTPUT_SYSLOG_WORKERS":                            "6",
		"BLITZ_OUTPUT_SYSLOG_FACILITY":                           "4",
		"BLITZ_OUTPUT_SYSLOG_APPNAME":                            "envapp",
		"BLITZ_OUTPUT_SYSLOG_HOSTNAME":                           "envhost",
		"BLITZ_OUTPUT_SYSLOG_PROCID":                             "envpid",
		"BLITZ_OUTPUT_SYSLOG_MSGID":                              "envmsg",
		"BLITZ_OUTPUT_SYSLOG_MAXDATAGRAMBYTES":                   "1200",
		"BLITZ_OUTPUT_SYSLOG_ENABLE_TLS":                         "true",
		"BLITZ_OUTPUT_SYSLOG_TLS_CERT":                           "/env/syslog_cert.pem",
		"BLITZ_OUTPUT_SYSLOG_TLS_KEY":                            "/env/syslog_key.pem",
		"BLITZ_OUTPUT_SYSLOG_TLS_CA":                             "/env/sys_ca1.pem,/env/sys_ca2.pem",
		"BLITZ_OUTPUT_SYSLOG_TLS_SKIP_VERIFY":                    "false",
		"BLITZ_OUTPUT_SYSLOG_TLS_MIN_VERSION":                    "1.2",
		"BLITZ_OUTPUT_FILE_PATH":                                 "/env/blitz.log",
		"BLITZ_OUTPUT_FILE_WORKERS":                              "3",
		"BLITZ_OUTPUT_FILE_ROTATION_MAXSIZEMB":                   "75",
		"BLITZ_OUTPUT_FILE_ROTATION_MAXBACKUPS":                  "6",
		"BLITZ_OUTPUT_FILE_ROTATION_MAXAGEDAYS":                  "20",
		"BLITZ_OUTPUT_FILE_ROTATION_COMPRESS":                    "false",
		"BLITZ_OUTPUT_FILE_ROTATION_LOCALTIME":                   "true",
		"BLITZ_OUTPUT_OTLP_GRPC_HOST":                            "collector.env.example",
		"BLITZ_OUTPUT_OTLP_GRPC_PORT":                            "4318",
		"BLITZ_OUTPUT_OTLP_GRPC_WORKERS":                         "5",
		"BLITZ_OUTPUT_OTLP_GRPC_BATCHTIMEOUT":                    "15s",
		"BLITZ_OUTPUT_OTLP_GRPC_REQUESTTIMEOUT":                  "20s",
		"BLITZ_OUTPUT_OTLP_GRPC_MAXQUEUESIZE":                    "8192",
		"BLITZ_OUTPUT_OTLP_GRPC_MAXEXPORTBATCHSIZE":              "2048",
		"BLITZ_OUTPUT_OTLP_GRPC_ENABLE_TLS":                      "true",
		"BLITZ_OUTPUT_OTLP_GRPC_TLS_INSECURE":                    "false",
		"BLITZ_OUTPUT_OTLP_GRPC_TLS_CERT":                        "/env/otlp_cert.pem",
		"BLITZ_OUTPUT_OTLP_GRPC_TLS_KEY":                         "/env/otlp_key.pem",
		"BLITZ_OUTPUT_OTLP_GRPC_TLS_CA":                          "/env/otlp_ca1.pem,/env/otlp_ca2.pem",
		"BLITZ_OUTPUT_OTLP_GRPC_TLS_SKIP_VERIFY":                 "false",
		"BLITZ_OUTPUT_OTLP_GRPC_TLS_MIN_VERSION":                 "1.2",
		"BLITZ_OUTPUT_HEC_HOST":                                  "hec.env.example",
		"BLITZ_OUTPUT_HEC_PORT":                                  "8089",
		"BLITZ_OUTPUT_HEC_TOKEN":                                 "env-hec-token",
		"BLITZ_OUTPUT_HEC_WORKERS":                               "3",
		"BLITZ_OUTPUT_HEC_BATCHSIZE":                             "75",
		"BLITZ_OUTPUT_HEC_BATCHTIMEOUT":                          "7s",
		"BLITZ_OUTPUT_HEC_EVENTFORMAT":                           "raw",
		"BLITZ_OUTPUT_HEC_ENABLEACK":                             "false",
		"BLITZ_OUTPUT_HEC_ACKPOLLINTERVAL":                       "15s",
		"BLITZ_OUTPUT_HEC_ACKTIMEOUT":                            "3m",
		"BLITZ_OUTPUT_HEC_MAXRETRIES":                            "2",
		"BLITZ_OUTPUT_HEC_SOURCE":                                "envapp",
		"BLITZ_OUTPUT_HEC_SOURCETYPE":                            "envlog",
		"BLITZ_OUTPUT_HEC_INDEX":                                 "dev",
		"BLITZ_OUTPUT_HEC_COMPRESSION":                           "gzip",
		"BLITZ_OUTPUT_HEC_MAXCONTENTLENGTH":                      "1048576",
		"BLITZ_OUTPUT_FLOW_HOST":                                 "10.0.0.8",
		"BLITZ_OUTPUT_FLOW_PORT":                                 "6343",
		"BLITZ_OUTPUT_FLOW_PROTOCOL":                             "netflow-v9",
		"BLITZ_OUTPUT_FLOW_VENDOR":                               "rflow",
		"BLITZ_OUTPUT_FLOW_AGENTIP":                              "10.0.0.2",
		"BLITZ_OUTPUT_PROMETHEUS_REMOTE_WRITE_ENDPOINT":          "http://rw-env.example.com/api/v1/write",
		"BLITZ_OUTPUT_PROMETHEUS_REMOTE_WRITE_VERSION":           "2.0",
		"BLITZ_OUTPUT_PROMETHEUS_REMOTE_WRITE_BATCHSIZE":         "300",
		"BLITZ_OUTPUT_PROMETHEUS_REMOTE_WRITE_BATCHTIMEOUT":      "7s",
		"BLITZ_OUTPUT_PROMETHEUS_REMOTE_WRITE_MAXBUFFEREDSERIES": "6000",
		"BLITZ_OUTPUT_PROMETHEUS_REMOTE_WRITE_TIMEOUT":           "25s",
		"BLITZ_OUTPUT_PROMETHEUS_SCRAPE_LISTENADDRESS":           "127.0.0.1:29464",
		"BLITZ_OUTPUT_PROMETHEUS_SCRAPE_METRICSPATH":             "/envmetrics",
		"BLITZ_OUTPUT_PROMETHEUS_SCRAPE_EMITTIMESTAMPS":          "true",
		"BLITZ_OUTPUT_PROMETHEUS_SCRAPE_METRICEXPIRATION":        "9m",
		"BLITZ_OUTPUT_SSE_LISTENADDRESS":                         "127.0.0.1:28080",
		"BLITZ_OUTPUT_SSE_PATH":                                  "/envevents",
		"BLITZ_OUTPUT_HEC_ENABLE_TLS":                            "false",
		"BLITZ_OUTPUT_HEC_TLS_CERT":                              "/env/hec_cert.pem",
		"BLITZ_OUTPUT_HEC_TLS_KEY":                               "/env/hec_key.pem",
		"BLITZ_OUTPUT_HEC_TLS_CA":                                "/env/hec_ca1.pem,/env/hec_ca2.pem",
		"BLITZ_OUTPUT_HEC_TLS_SKIP_VERIFY":                       "true",
		"BLITZ_OUTPUT_HEC_TLS_MIN_VERSION":                       "1.2",
		"BLITZ_OUTPUT_STDOUT_FLUSHINTERVAL":                      "75ms",
		"BLITZ_METRICS_PORT":                                     "9100",
		"BLITZ_TELEMETRY_TRACES_OTLPENDPOINT":                    "traces.env.example:4317",
		"BLITZ_TELEMETRY_TRACES_INSECURE":                        "true",
		"BLITZ_TELEMETRY_TRACES_PERBATCHSPANS":                   "true",
		"BLITZ_TELEMETRY_LOGS_OTLPENDPOINT":                      "logs.env.example:4317",
		"BLITZ_TELEMETRY_LOGS_INSECURE":                          "true",
		"BLITZ_GENERATOR_FLOW_EXPORTERVENDOR":                    "arista",
		"BLITZ_GENERATOR_F5_WORKERS":                             "3",
		"BLITZ_GENERATOR_F5_RATE":                                "2s",
		"BLITZ_GENERATOR_F5_HOSTNAME":                            "env-bigip",
		"BLITZ_GENERATOR_F5_SEED":                                "7",
		"BLITZ_GENERATOR_F5_ENABLEDPRODUCTS":                     "dns,afm",
		"BLITZ_ENVIRONMENT_SEED_CONFIG_SHARED":                   "4294967298",
		"BLITZ_ENVIRONMENT_SEED_CONFIG_SYSTEMS":                  "0",
		"BLITZ_ENVIRONMENT_SEED_CONFIG_USERS":                    "-2",
		"BLITZ_ENVIRONMENT_SEED_CONFIG_GROUPS":                   "13",
		"BLITZ_ENVIRONMENT_SEED_CONFIG_SERVICES":                 "14",
		"BLITZ_ENVIRONMENT_SEED_CONFIG_APPLICATIONS":             "15",
		"BLITZ_ENVIRONMENT_SEED_CONFIG_NETWORKS":                 "16",
		"BLITZ_ENVIRONMENT_SEED_CONFIG_DOMAINS":                  "17",
		"BLITZ_ENVIRONMENT_SEED_CONFIG_STORAGE_SYSTEMS":          "18",
		"BLITZ_ENVIRONMENT_SEED_CONFIG_NETWORK_SYSTEMS":          "19",
		"BLITZ_ENVIRONMENT_SEED_CONFIG_MACHINE_TYPES":            "20",
		"BLITZ_ENVIRONMENT_SEED_CONFIG_TIME":                     "21",
		"BLITZ_ENVIRONMENT_SEED_CONFIG_PHYSICAL_LOCATIONS":       "22",
		"BLITZ_ENVIRONMENT_SEED_CONFIG_SECURITY":                 "23",
		"BLITZ_ENVIRONMENT_SEED_CONFIG_RELATIONSHIPS":            "24",
		"BLITZ_ENVIRONMENT_SEED_CONFIG_CHANGE_EVENTS":            "25",
		"BLITZ_ENVIRONMENT_SEED_CONFIG_HARDWARE":                 "26",
		"BLITZ_ENVIRONMENT_SEED_CONFIG_TRAFFIC":                  "28",
		"BLITZ_ENVIRONMENT_TRAFFIC_ENABLED":                      "true",
		"BLITZ_ENVIRONMENT_DOMAIN_NAME":                          "lab.example.com",
		"BLITZ_ENVIRONMENT_DOMAIN_TYPE":                          "windows",
		"BLITZ_ENVIRONMENT_CHANGE_EVENTS_ENABLED":                "true",
		"BLITZ_ENVIRONMENT_CHANGE_EVENTS_DURATION":               "30m",
		"BLITZ_ENVIRONMENT_CHANGE_EVENTS_PERIOD":                 "200h",
		"BLITZ_ENVIRONMENT_SEED_CONFIG_FAILURES":                 "27",
		"BLITZ_ENVIRONMENT_FAILURES_ENABLED":                     "true",
		"BLITZ_ENVIRONMENT_FAILURES_COUNT":                       "8",
	}
}

func TestOverrideDefaults(t *testing.T) {
	// FIX override defaults must come from the generator's own DefaultConfig.
	fixDefaults := fixgen.DefaultConfig()
	flagSet := pflag.NewFlagSet("test", pflag.PanicOnError)
	overrides := DefaultOverrides()
	for _, override := range overrides {
		require.NoError(t, override.Bind(flagSet))
	}

	viper.SetConfigType("yaml")
	viper.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	viper.AutomaticEnv()

	cfg := NewConfig()
	err := viper.Unmarshal(cfg)
	require.NoError(t, err)

	// build expected config and compare full struct
	expectedCfg := &Config{
		Logging: Logging{
			Type:  LoggingTypeStdout,
			Level: LogLevelInfo,
			File: LoggingFileConfig{
				Path: DefaultLoggingFilePath,
				Rotation: FileRotationConfig{
					MaxSizeMB:  DefaultFileRotationMaxSizeMB,
					MaxBackups: DefaultFileRotationMaxBackups,
					MaxAgeDays: DefaultFileRotationMaxAgeDays,
					Compress:   true,
					LocalTime:  false,
				},
			},
		},
		Generator: Generator{
			Type:  GeneratorTypeNop,
			Count: 0,
			JSON: JSONGeneratorConfig{
				Workers: 1,
				Rate:    1 * time.Second,
				Type:    "default",
			},
			Winevt: WinevtGeneratorConfig{
				Workers: 1,
				Rate:    1 * time.Second,
			},
			PaloAlto: PaloAltoGeneratorConfig{
				Workers: 1,
				Rate:    1 * time.Second,
			},
			Apache: ApacheGeneratorConfig{
				Workers: 1,
				Rate:    1 * time.Second,
			},
			ApacheCombined: ApacheCombinedGeneratorConfig{
				Workers: 1,
				Rate:    1 * time.Second,
			},
			ApacheError: ApacheErrorGeneratorConfig{
				Workers: 1,
				Rate:    1 * time.Second,
			},
			Nginx: NginxGeneratorConfig{
				Workers: 1,
				Rate:    1 * time.Second,
			},
			Postgres: PostgresGeneratorConfig{
				Workers: 1,
				Rate:    1 * time.Second,
			},
			Kubernetes: KubernetesGeneratorConfig{
				Workers: 1,
				Rate:    1 * time.Second,
				Format:  "cri-o",
			},
			Filegen: FileGeneratorConfig{
				Workers:      1,
				Rate:         1 * time.Second,
				Source:       "",
				CacheEnabled: true,
				CacheTTL:     0,
				Mode:         FileModeRandom,
				Seed:         -1,
			},
			Okta: OktaGeneratorConfig{
				Workers: 1,
				Rate:    1 * time.Second,
			},
			Hardware: HardwareGeneratorConfig{Rate: 1 * time.Second, Kind: "system"},
			HostMetrics: HostMetricsGeneratorConfig{
				Rate:     1 * time.Second,
				OS:       "linux",
				Scrapers: []string{},
				Seed:     -1,
			},
			Traces: TracesGeneratorConfig{
				Workers: 1,
				Rate:    1 * time.Second,
				Seed:    -1,
			},
			Flow: FlowGeneratorConfig{
				Workers:  1,
				Rate:     1 * time.Second,
				Scenario: DefaultFlowScenario,
				Seed:     DefaultFlowSeed,
			},
			Wel: WelGeneratorConfig{
				Workers:            1,
				Rate:               1 * time.Second,
				Channels:           []string{},
				Domain:             "",
				Role:               "",
				ManageEventSources: false,
			},
			FIX: FIXGeneratorConfig{
				Workers:           fixDefaults.Workers,
				Rate:              fixDefaults.Rate,
				Version:           fixDefaults.Version.String(),
				SenderCompID:      fixDefaults.SenderCompID,
				TargetCompID:      fixDefaults.TargetCompID,
				EnabledCategories: []string{},
				Seed:              fixDefaults.Seed,
			},
			F5: F5GeneratorConfig{
				Workers:         1,
				Rate:            1 * time.Second,
				Hostname:        "",
				EnabledProducts: []string{},
				Seed:            -1,
			},
		},
		Control: Control{Transport: "socket", Address: DefaultControlAddress},
		Coordination: Coordination{
			Servers:           []string{},
			Partitions:        []string{},
			Simulation:        "default",
			HeartbeatInterval: 2 * time.Second,
			MemberTimeout:     10 * time.Second,
			StartTimeout:      30 * time.Second,
			TLS:               TLS{CertificateAuthority: []string{}, MinTLSVersion: TLSVersion12},
		},
		OnFinish: "exit",
		Output: Output{
			Type: OutputTypeNop,
			UDP:  UDPOutputConfig{Host: "", Port: 0, Workers: 1},
			TCP: TCPOutputConfig{
				Host:      "",
				Port:      0,
				Workers:   1,
				EnableTLS: false,
				TLS: TLS{
					MinTLSVersion:        "1.2",
					CertificateAuthority: []string{},
				},
			},
			Syslog: SyslogOutputConfig{
				Host:      "",
				Port:      0,
				Transport: SyslogTransport("udp"),
				RFC:       SyslogRFC("5424"),
				Workers:   1,
				Facility:  1,
				AppName:   "blitz",
				Hostname:  "",
				ProcID:    "",
				MsgID:     "",
				// default 0 means no truncation
				MaxDatagramBytes: 0,
				EnableTLS:        false,
				TLS: TLS{
					MinTLSVersion:        "1.2",
					CertificateAuthority: []string{},
				},
			},
			File: FileOutputConfig{
				Path:    "",
				Workers: 1,
				Rotation: FileRotationConfig{
					MaxSizeMB:  DefaultFileRotationMaxSizeMB,
					MaxBackups: DefaultFileRotationMaxBackups,
					MaxAgeDays: DefaultFileRotationMaxAgeDays,
					Compress:   true,
					LocalTime:  false,
				},
			},
			OTLPGrpc: OTLPGrpcOutputConfig{
				Host:               DefaultOTLPGrpcHost,
				Port:               DefaultOTLPGrpcPort,
				Workers:            DefaultOTLPGrpcWorkers,
				BatchTimeout:       DefaultOTLPGrpcBatchTimeout,
				RequestTimeout:     DefaultOTLPGrpcRequestTimeout,
				MaxQueueSize:       DefaultOTLPGrpcMaxQueueSize,
				MaxExportBatchSize: DefaultOTLPGrpcMaxExportBatchSize,
				EnableTLS:          false,
				TLS: TLS{
					MinTLSVersion:        "1.2",
					CertificateAuthority: []string{},
				},
			},
			HEC: HECOutputConfig{
				Port:            DefaultHECPort,
				Workers:         DefaultHECWorkers,
				BatchSize:       DefaultHECBatchSize,
				BatchTimeout:    DefaultHECBatchTimeout,
				EventFormat:     DefaultHECEventFormat,
				EnableACK:       DefaultHECEnableACK,
				ACKPollInterval: DefaultHECACKPollInterval,
				ACKTimeout:      DefaultHECACKTimeout,
				MaxRetries:      DefaultHECMaxRetries,
				Source:          DefaultHECSource,
				SourceType:      DefaultHECSourceType,
				Compression:     DefaultHECCompression,
				EnableTLS:       DefaultHECEnableTLS,
				TLS: TLS{
					MinTLSVersion:        "1.2",
					CertificateAuthority: []string{},
				},
			},
			Stdout: StdoutOutputConfig{
				FlushInterval: DefaultStdoutFlushInterval,
			},
			Flow: FlowOutputConfig{
				Host:     DefaultFlowOutputHost,
				Port:     DefaultFlowOutputPort,
				Protocol: DefaultFlowProtocol,
			},
			PrometheusRemoteWrite: PrometheusRemoteWriteOutputConfig{
				Version:           DefaultPromRWVersion,
				BatchSize:         DefaultPromRWBatchSize,
				BatchTimeout:      DefaultPromRWBatchTimeout,
				MaxBufferedSeries: DefaultPromRWMaxBufferedSeries,
				Timeout:           DefaultPromRWTimeout,
			},
			PrometheusScrape: PrometheusScrapeOutputConfig{
				ListenAddress:    DefaultPromScrapeListenAddress,
				MetricsPath:      DefaultPromScrapeMetricsPath,
				MetricExpiration: DefaultPromScrapeMetricExpiration,
			},
			SSE: SSEOutputConfig{ListenAddress: DefaultSSEListenAddress, Path: DefaultSSEPath},
		},
		Metrics: Metrics{
			Port: DefaultMetricsPort,
		},
	}
	require.Equal(t, expectedCfg, cfg)
}

func TestOverrideFlags(t *testing.T) {
	// Ensure environment variables cannot interfere with flag-based expectations
	// Unset these env vars to prevent interference with flag parsing
	t.Setenv("BLITZ_OUTPUT_OTLP_GRPC_TLS_INSECURE", "")
	t.Setenv("BLITZ_OUTPUT_OTLP_GRPC_TLS_SKIP_VERIFY", "")

	flagSet := pflag.NewFlagSet("test", pflag.PanicOnError)
	args := getTestOverrideFlagsArgs()

	overrides := DefaultOverrides()
	for _, override := range overrides {
		require.NoError(t, override.Bind(flagSet))
	}

	require.NoError(t, flagSet.Parse(args))

	viper.SetConfigType("yaml")
	viper.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	// NOTE: Do NOT call viper.AutomaticEnv() here - we're testing flag overrides without environment variables

	cfg := NewConfig()
	err := viper.Unmarshal(cfg)
	require.NoError(t, err)

	// build expected config and compare full struct
	expectedCfg := &Config{
		Logging: Logging{
			Type:  LoggingTypeStdout,
			Level: LogLevelWarn,
			File: LoggingFileConfig{
				Path: "/test/logging/path.log",
				Rotation: FileRotationConfig{
					MaxSizeMB:  50,
					MaxBackups: 5,
					MaxAgeDays: 10,
					Compress:   false,
					LocalTime:  true,
				},
			},
		},
		Generator: Generator{
			Type:  GeneratorTypeJSON,
			Count: 500,
			JSON: JSONGeneratorConfig{
				Workers: 5,
				Rate:    500 * time.Millisecond,
				Type:    "pii",
			},
			Winevt: WinevtGeneratorConfig{
				Workers: 4,
				Rate:    200 * time.Millisecond,
			},
			PaloAlto: PaloAltoGeneratorConfig{
				Workers: 6,
				Rate:    750 * time.Millisecond,
			},
			Apache: ApacheGeneratorConfig{
				Workers: 8,
				Rate:    300 * time.Millisecond,
			},
			ApacheCombined: ApacheCombinedGeneratorConfig{
				Workers: 10,
				Rate:    150 * time.Millisecond,
			},
			ApacheError: ApacheErrorGeneratorConfig{
				Workers: 12,
				Rate:    200 * time.Millisecond,
			},
			Nginx: NginxGeneratorConfig{
				Workers: 14,
				Rate:    100 * time.Millisecond,
			},
			Postgres: PostgresGeneratorConfig{
				Workers: 16,
				Rate:    80 * time.Millisecond,
			},
			Kubernetes: KubernetesGeneratorConfig{
				Workers: 18,
				Rate:    60 * time.Millisecond,
				Format:  "cri-o",
			},
			Filegen: FileGeneratorConfig{
				Workers:      20,
				Rate:         50 * time.Millisecond,
				Source:       "/var/log",
				CacheEnabled: false,
				CacheTTL:     0,
				Mode:         FileModeReplay,
				Seed:         9,
			},
			Okta: OktaGeneratorConfig{
				Workers: 22,
				Rate:    40 * time.Millisecond,
			},
			Hardware: HardwareGeneratorConfig{Rate: 6 * time.Second, Kind: "mainframe"},
			HostMetrics: HostMetricsGeneratorConfig{
				Workers:  3,
				Rate:     5 * time.Second,
				OS:       "windows",
				Hostname: "test-host",
				Scrapers: []string{"cpu", "memory"},
				Seed:     0,
			},
			Traces: TracesGeneratorConfig{
				Workers: 2,
				Rate:    500 * time.Millisecond,
				Seed:    -11,
			},
			Flow: FlowGeneratorConfig{
				Workers:        3,
				Rate:           250 * time.Millisecond,
				Scenario:       "wan-edge",
				ExporterVendor: "juniper",
				Seed:           7,
			},
			Wel: WelGeneratorConfig{
				Workers:            3,
				Rate:               500 * time.Millisecond,
				Channels:           []string{"Security", "System"},
				Computer:           "FLAG-PC",
				Domain:             "FLAGDOMAIN",
				Role:               "dc",
				ManageEventSources: false,
			},
			FIX: FIXGeneratorConfig{
				Workers:           3,
				Rate:              250 * time.Millisecond,
				Version:           "5.0sp2",
				SenderCompID:      "FLAGSND",
				TargetCompID:      "FLAGTGT",
				EnabledCategories: []string{"equities", "fx"},
				Seed:              -5,
			},
			F5: F5GeneratorConfig{
				Workers:         4,
				Rate:            250 * time.Millisecond,
				Hostname:        "flag-bigip",
				EnabledProducts: []string{"afm", "asm"},
				Seed:            42,
			},
		},
		Control: Control{Enabled: true, Transport: "https", Socket: "/flag/control.sock", Address: "flag:9181", TokenFile: "/flag/token",
			TLS: ControlTLS{Certificate: "/flag/control.pem", PrivateKey: "/flag/control-key.pem"}},
		Coordination: Coordination{
			Servers:             []string{"nats://flag-a:4222", "nats://flag-b:4222"},
			Simulation:          "flag-sim",
			Instance:            "flag-a",
			EnvironmentProvider: "flag-b",
			Partitions:          []string{"flag-a", "flag-b"},
			HeartbeatInterval:   3 * time.Second,
			MemberTimeout:       15 * time.Second,
			StartTimeout:        45 * time.Second,
			Username:            "flag-user",
			Password:            "flag-pass",
			Token:               "flag-token",
			CredentialsFile:     "/flag/a.creds",
			EnableTLS:           true,
			TLS: TLS{
				Certificate:          "/flag/cert.pem",
				PrivateKey:           "/flag/key.pem",
				CertificateAuthority: []string{"/flag/ca.pem"},
				InsecureSkipVerify:   true,
				MinTLSVersion:        TLSVersion13,
			},
		},
		OnFinish: "idle",
		Output: Output{
			Type: OutputTypeOTLPGrpc,
			UDP:  UDPOutputConfig{Host: "udp.example.com", Port: 1514, Workers: 2},
			TCP: TCPOutputConfig{
				Host:      "127.0.0.1",
				Port:      9090,
				Workers:   3,
				EnableTLS: true,
				TLS: TLS{
					Certificate:          "/path/to/cert.pem",
					PrivateKey:           "/path/to/key.pem",
					CertificateAuthority: []string{"/path/to/ca1.pem", "/path/to/ca2.pem"},
					InsecureSkipVerify:   true,
					MinTLSVersion:        "1.2",
				},
			},
			Syslog: SyslogOutputConfig{
				Host:      "syslog.example.com",
				Port:      5514,
				Transport: SyslogTransport("tcp"),
				RFC:       SyslogRFC("3164"),
				Workers:   4,
				Facility:  3,
				AppName:   "myapp",
				Hostname:  "myhost",
				ProcID:    "pid42",
				MsgID:     "msg42",
				// set even though TCP ignores it; present for completeness
				MaxDatagramBytes: 1400,
				EnableTLS:        true,
				TLS: TLS{
					Certificate:          "/path/to/syslog_cert.pem",
					PrivateKey:           "/path/to/syslog_key.pem",
					CertificateAuthority: []string{"/path/to/sys_ca1.pem", "/path/to/sys_ca2.pem"},
					InsecureSkipVerify:   true,
					MinTLSVersion:        "1.3",
				},
			},
			File: FileOutputConfig{
				Path:    "/tmp/blitz.log",
				Workers: 2,
				Rotation: FileRotationConfig{
					MaxSizeMB:  50,
					MaxBackups: 5,
					MaxAgeDays: 10,
					Compress:   true,
					LocalTime:  true,
				},
			},
			OTLPGrpc: OTLPGrpcOutputConfig{
				Host:               "collector.example.com",
				Port:               4317,
				Workers:            3,
				BatchTimeout:       10 * time.Second,
				RequestTimeout:     15 * time.Second,
				MaxQueueSize:       4096,
				MaxExportBatchSize: 1024,
				EnableTLS:          true,
				TLS: TLS{
					Certificate:          "/path/to/otlp_cert.pem",
					PrivateKey:           "/path/to/otlp_key.pem",
					CertificateAuthority: []string{"/path/to/otlp_ca1.pem", "/path/to/otlp_ca2.pem"},
					InsecureSkipVerify:   false,
					Insecure:             false,
					MinTLSVersion:        "1.3",
				},
			},
			HEC: HECOutputConfig{
				Host:            "hec.example.com",
				Port:            8088,
				Token:           "my-hec-token",
				Workers:         2,
				BatchSize:       50,
				BatchTimeout:    3 * time.Second,
				EventFormat:     "parsed",
				EnableACK:       true,
				ACKPollInterval: 5 * time.Second,
				ACKTimeout:      2 * time.Minute,
				MaxRetries:      5,
				Source:          "myapp",
				SourceType:      "mylog",
				Index:           "main",
				EnableTLS:       true,
				TLS: TLS{
					Certificate:          "/path/to/hec_cert.pem",
					PrivateKey:           "/path/to/hec_key.pem",
					CertificateAuthority: []string{"/path/to/hec_ca1.pem", "/path/to/hec_ca2.pem"},
					InsecureSkipVerify:   true,
					MinTLSVersion:        "1.3",
				},
				Compression:      "gzip",
				MaxContentLength: 2097152,
			},
			Stdout: StdoutOutputConfig{
				FlushInterval: 50 * time.Millisecond,
			},
			Flow: FlowOutputConfig{
				Host:     "10.0.0.9",
				Port:     4739,
				Protocol: "ipfix",
				Vendor:   "appflow",
				AgentIP:  "10.0.0.1",
			},
			PrometheusRemoteWrite: PrometheusRemoteWriteOutputConfig{
				Endpoint:          "http://rw.example.com/api/v1/write",
				Version:           "2.0",
				BatchSize:         250,
				BatchTimeout:      10 * time.Second,
				MaxBufferedSeries: 4000,
				Timeout:           20 * time.Second,
			},
			PrometheusScrape: PrometheusScrapeOutputConfig{
				ListenAddress:    "127.0.0.1:19464",
				MetricsPath:      "/flagmetrics",
				EmitTimestamps:   true,
				MetricExpiration: 7 * time.Minute,
			},
			SSE: SSEOutputConfig{ListenAddress: "127.0.0.1:18080", Path: "/flagevents"},
		},
		Environment: EnvironmentConfig{SeedConfig: EnvironmentSeedConfig{
			Shared:         i64(4294967297),
			Systems:        i64(0),
			Users:          i64(-1),
			Groups:         i64(3),
			Services:       i64(4),
			Applications:   i64(5),
			Networks:       i64(6),
			Domains:        i64(7),
			StorageSystems: i64(8),
			NetworkSystems: i64(9),
			MachineTypes:   i64(10),
			Time:           i64(11),

			PhysicalLocations: i64(12),
			Security:          i64(13),
			Relationships:     i64(14),
			ChangeEvents:      i64(15),
			Hardware:          i64(16),
			Failures:          i64(17),
			Traffic:           i64(18),
		}, ChangeEvents: EnvironmentChangeEvents{Enabled: true, Duration: 20 * time.Minute, Period: 100 * time.Hour},
			DomainName: "corp.example.com", DomainType: "windows",
			Failures: EnvironmentFailures{Enabled: true, Count: 7}, Traffic: EnvironmentTraffic{Enabled: true}},
		Metrics: Metrics{
			Port: 8080,
		},
		Telemetry: Telemetry{
			Traces: TracesTelemetry{
				OTLPEndpoint:  "traces.example:4317",
				Insecure:      true,
				PerBatchSpans: true,
			},
			Logs: LogsTelemetry{
				OTLPEndpoint: "logs.example:4317",
				Insecure:     true,
			},
		},
	}
	require.Equal(t, expectedCfg, cfg)
}

func TestOverrideEnvs(t *testing.T) {
	envs := getTestOverrideEnvs()
	setEnvs(t, envs)

	flagSet := pflag.NewFlagSet("test", pflag.PanicOnError)
	overrides := DefaultOverrides()
	for _, override := range overrides {
		require.NoError(t, override.Bind(flagSet))
	}

	viper.SetConfigType("yaml")
	viper.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	viper.AutomaticEnv()

	cfg := NewConfig()
	err := viper.Unmarshal(cfg)
	require.NoError(t, err)

	// build expected config and compare full struct
	expectedCfg := &Config{
		Logging: Logging{
			Type:  LoggingTypeStdout,
			Level: LogLevelError,
			File: LoggingFileConfig{
				Path: "/env/logging/path.log",
				Rotation: FileRotationConfig{
					MaxSizeMB:  75,
					MaxBackups: 6,
					MaxAgeDays: 20,
					Compress:   false,
					LocalTime:  true,
				},
			},
		},
		Generator: Generator{
			Type:  GeneratorTypeWinevt,
			Count: 1000,
			JSON: JSONGeneratorConfig{
				Workers: 3,
				Rate:    250 * time.Millisecond,
				Type:    "default",
			},
			Winevt: WinevtGeneratorConfig{
				Workers: 2,
				Rate:    750 * time.Millisecond,
			},
			PaloAlto: PaloAltoGeneratorConfig{
				Workers: 7,
				Rate:    150 * time.Millisecond,
			},
			Apache: ApacheGeneratorConfig{
				Workers: 9,
				Rate:    450 * time.Millisecond,
			},
			ApacheCombined: ApacheCombinedGeneratorConfig{
				Workers: 11,
				Rate:    250 * time.Millisecond,
			},
			ApacheError: ApacheErrorGeneratorConfig{
				Workers: 13,
				Rate:    350 * time.Millisecond,
			},
			Nginx: NginxGeneratorConfig{
				Workers: 15,
				Rate:    250 * time.Millisecond,
			},
			Postgres: PostgresGeneratorConfig{
				Workers: 17,
				Rate:    300 * time.Millisecond,
			},
			Kubernetes: KubernetesGeneratorConfig{
				Workers: 19,
				Rate:    250 * time.Millisecond,
				Format:  "cri-o",
			},
			Filegen: FileGeneratorConfig{
				Workers:      21,
				Rate:         45 * time.Millisecond,
				Source:       "syslog_generic",
				CacheEnabled: false,
				CacheTTL:     0,
				Mode:         FileModeReplay,
				Seed:         4,
			},
			Okta: OktaGeneratorConfig{
				Workers: 23,
				Rate:    35 * time.Millisecond,
			},
			Hardware: HardwareGeneratorConfig{Rate: 7 * time.Second, Kind: "hci_node"},
			HostMetrics: HostMetricsGeneratorConfig{
				Workers:  4,
				Rate:     10 * time.Second,
				OS:       "linux",
				Hostname: "env-host",
				Scrapers: []string{"disk", "network"},
				Seed:     0,
			},
			Traces: TracesGeneratorConfig{
				Workers: 5,
				Rate:    2 * time.Second,
				Seed:    -13,
			},
			Flow: FlowGeneratorConfig{
				Workers:        5,
				Rate:           750 * time.Millisecond,
				Scenario:       "datacenter",
				ExporterVendor: "arista",
				Seed:           11,
			},
			Wel: WelGeneratorConfig{
				Workers:            3,
				Rate:               500 * time.Millisecond,
				Channels:           []string{"Security", "System"},
				Computer:           "ENV-PC",
				Domain:             "ENVDOMAIN",
				Role:               "dc",
				ManageEventSources: false,
			},
			FIX: FIXGeneratorConfig{
				Workers:           3,
				Rate:              750 * time.Millisecond,
				Version:           "4.2",
				SenderCompID:      "ENVSND",
				TargetCompID:      "ENVTGT",
				EnabledCategories: []string{"futures", "options"},
				Seed:              -3,
			},
			F5: F5GeneratorConfig{
				Workers:         3,
				Rate:            2 * time.Second,
				Hostname:        "env-bigip",
				EnabledProducts: []string{"dns", "afm"},
				Seed:            7,
			},
		},
		Control: Control{Enabled: true, Transport: "http", Socket: "/env/control.sock", Address: "env:9182", TokenFile: "/env/token",
			TLS: ControlTLS{Certificate: "/env/control.pem", PrivateKey: "/env/control-key.pem"}},
		Coordination: Coordination{
			Servers:             []string{"nats://env:4222"},
			Simulation:          "env-sim",
			Instance:            "env-a",
			EnvironmentProvider: "env-b",
			Partitions:          []string{"env-a", "env-b"},
			HeartbeatInterval:   4 * time.Second,
			MemberTimeout:       20 * time.Second,
			StartTimeout:        50 * time.Second,
			Username:            "env-user",
			Password:            "env-pass",
			Token:               "env-token",
			CredentialsFile:     "/env/a.creds",
			EnableTLS:           true,
			TLS: TLS{
				Certificate:          "/env/cert.pem",
				PrivateKey:           "/env/key.pem",
				CertificateAuthority: []string{"/env/ca.pem"},
				InsecureSkipVerify:   true,
				MinTLSVersion:        TLSVersion13,
			},
		},
		OnFinish: "idle",
		Output: Output{
			Type: OutputTypeFile,
			UDP:  UDPOutputConfig{Host: "udp.env.example", Port: 5514, Workers: 4},
			TCP: TCPOutputConfig{
				Host:      "tcp.env.example",
				Port:      8081,
				Workers:   2,
				EnableTLS: true,
				TLS: TLS{
					Certificate:          "/env/cert.pem",
					PrivateKey:           "/env/key.pem",
					CertificateAuthority: []string{"/env/ca1.pem", "/env/ca2.pem"},
					InsecureSkipVerify:   true,
					MinTLSVersion:        "1.3",
				},
			},
			Syslog: SyslogOutputConfig{
				Host:             "syslog.env.example",
				Port:             6514,
				Transport:        SyslogTransport("tcp"),
				RFC:              SyslogRFC("5424"),
				Workers:          6,
				Facility:         4,
				AppName:          "envapp",
				Hostname:         "envhost",
				ProcID:           "envpid",
				MsgID:            "envmsg",
				MaxDatagramBytes: 1200,
				EnableTLS:        true,
				TLS: TLS{
					Certificate:          "/env/syslog_cert.pem",
					PrivateKey:           "/env/syslog_key.pem",
					CertificateAuthority: []string{"/env/sys_ca1.pem", "/env/sys_ca2.pem"},
					InsecureSkipVerify:   false,
					MinTLSVersion:        "1.2",
				},
			},
			File: FileOutputConfig{
				Path:    "/env/blitz.log",
				Workers: 3,
				Rotation: FileRotationConfig{
					MaxSizeMB:  75,
					MaxBackups: 6,
					MaxAgeDays: 20,
					Compress:   false,
					LocalTime:  true,
				},
			},
			OTLPGrpc: OTLPGrpcOutputConfig{
				Host:               "collector.env.example",
				Port:               4318,
				Workers:            5,
				BatchTimeout:       15 * time.Second,
				RequestTimeout:     20 * time.Second,
				MaxQueueSize:       8192,
				MaxExportBatchSize: 2048,
				EnableTLS:          true,
				TLS: TLS{
					Certificate:          "/env/otlp_cert.pem",
					PrivateKey:           "/env/otlp_key.pem",
					CertificateAuthority: []string{"/env/otlp_ca1.pem", "/env/otlp_ca2.pem"},
					InsecureSkipVerify:   false,
					Insecure:             false,
					MinTLSVersion:        "1.2",
				},
			},
			HEC: HECOutputConfig{
				Host:            "hec.env.example",
				Port:            8089,
				Token:           "env-hec-token",
				Workers:         3,
				BatchSize:       75,
				BatchTimeout:    7 * time.Second,
				EventFormat:     "raw",
				EnableACK:       false,
				ACKPollInterval: 15 * time.Second,
				ACKTimeout:      3 * time.Minute,
				MaxRetries:      2,
				Source:          "envapp",
				SourceType:      "envlog",
				Index:           "dev",
				EnableTLS:       false,
				TLS: TLS{
					Certificate:          "/env/hec_cert.pem",
					PrivateKey:           "/env/hec_key.pem",
					CertificateAuthority: []string{"/env/hec_ca1.pem", "/env/hec_ca2.pem"},
					InsecureSkipVerify:   true,
					MinTLSVersion:        "1.2",
				},
				Compression:      "gzip",
				MaxContentLength: 1048576,
			},
			Stdout: StdoutOutputConfig{
				FlushInterval: 75 * time.Millisecond,
			},
			Flow: FlowOutputConfig{
				Host:     "10.0.0.8",
				Port:     6343,
				Protocol: "netflow-v9",
				Vendor:   "rflow",
				AgentIP:  "10.0.0.2",
			},
			PrometheusRemoteWrite: PrometheusRemoteWriteOutputConfig{
				Endpoint:          "http://rw-env.example.com/api/v1/write",
				Version:           "2.0",
				BatchSize:         300,
				BatchTimeout:      7 * time.Second,
				MaxBufferedSeries: 6000,
				Timeout:           25 * time.Second,
			},
			PrometheusScrape: PrometheusScrapeOutputConfig{
				ListenAddress:    "127.0.0.1:29464",
				MetricsPath:      "/envmetrics",
				EmitTimestamps:   true,
				MetricExpiration: 9 * time.Minute,
			},
			SSE: SSEOutputConfig{ListenAddress: "127.0.0.1:28080", Path: "/envevents"},
		},
		Environment: EnvironmentConfig{SeedConfig: EnvironmentSeedConfig{
			Shared:         i64(4294967298),
			Systems:        i64(0),
			Users:          i64(-2),
			Groups:         i64(13),
			Services:       i64(14),
			Applications:   i64(15),
			Networks:       i64(16),
			Domains:        i64(17),
			StorageSystems: i64(18),
			NetworkSystems: i64(19),
			MachineTypes:   i64(20),
			Time:           i64(21),

			PhysicalLocations: i64(22),
			Security:          i64(23),
			Relationships:     i64(24),
			ChangeEvents:      i64(25),
			Hardware:          i64(26),
			Failures:          i64(27),
			Traffic:           i64(28),
		}, ChangeEvents: EnvironmentChangeEvents{Enabled: true, Duration: 30 * time.Minute, Period: 200 * time.Hour},
			DomainName: "lab.example.com", DomainType: "windows",
			Failures: EnvironmentFailures{Enabled: true, Count: 8}, Traffic: EnvironmentTraffic{Enabled: true}},
		Metrics: Metrics{
			Port: 9100,
		},
		Telemetry: Telemetry{
			Traces: TracesTelemetry{
				OTLPEndpoint:  "traces.env.example:4317",
				Insecure:      true,
				PerBatchSpans: true,
			},
			Logs: LogsTelemetry{
				OTLPEndpoint: "logs.env.example:4317",
				Insecure:     true,
			},
		},
	}
	require.Equal(t, expectedCfg, cfg)
}

// setEnvs sets the given environment variables.
func setEnvs(t *testing.T, envs map[string]string) {
	for k, v := range envs {
		t.Setenv(k, v)
	}
}

// TestOverrideCoverage validates that all configuration overrides are tested in
// TestOverrideFlags and TestOverrideEnvs. This test ensures complete coverage
// and helps prevent missing test cases when new overrides are added.
func TestOverrideCoverage(t *testing.T) {
	allOverrides := DefaultOverrides()
	testedFlags := getTestOverrideFlagsArgs()
	testedEnvs := getTestOverrideEnvs()

	// Build sets of tested flags and env vars for quick lookup
	testedFlagSet := make(map[string]bool)
	for i := range testedFlags {
		if after, ok := strings.CutPrefix(testedFlags[i], "--"); ok {
			flagName := after
			// Handle both --flag value and --flag=value formats
			if idx := strings.Index(flagName, "="); idx != -1 {
				flagName = flagName[:idx]
			}
			testedFlagSet[flagName] = true
		}
	}

	testedEnvSet := make(map[string]bool)
	for env := range testedEnvs {
		testedEnvSet[env] = true
	}

	// Track missing coverage
	var missingFlags []string
	var missingEnvs []string

	// Check each override
	for _, override := range allOverrides {
		// Check flag coverage
		if !testedFlagSet[override.Flag] {
			missingFlags = append(missingFlags, fmt.Sprintf("  - Flag: %s (Field: %s, Env: %s)", override.Flag, override.Field, override.Env))
		}

		// Check env coverage
		if !testedEnvSet[override.Env] {
			missingEnvs = append(missingEnvs, fmt.Sprintf("  - Env: %s (Field: %s, Flag: %s)", override.Env, override.Field, override.Flag))
		}
	}

	// Report any missing coverage
	if len(missingFlags) > 0 || len(missingEnvs) > 0 {
		var report strings.Builder
		report.WriteString("Missing test coverage detected:\n\n")

		if len(missingFlags) > 0 {
			report.WriteString(fmt.Sprintf("Missing flags in TestOverrideFlags (%d):\n", len(missingFlags)))
			for _, missing := range missingFlags {
				report.WriteString(missing)
				report.WriteString("\n")
			}
			report.WriteString("\n")
		}

		if len(missingEnvs) > 0 {
			report.WriteString(fmt.Sprintf("Missing env vars in TestOverrideEnvs (%d):\n", len(missingEnvs)))
			for _, missing := range missingEnvs {
				report.WriteString(missing)
				report.WriteString("\n")
			}
		}

		t.Errorf("%s", report.String())
	}
}

// TestHostMetricsWorkersFlagDeprecated asserts the removed
// --generator-hostmetrics-workers flag stays registered but is marked
// deprecated for the warning window, so CLI users see a warning instead of an
// unknown-flag failure.
func TestHostMetricsWorkersFlagDeprecated(t *testing.T) {
	flagSet := pflag.NewFlagSet("test", pflag.ContinueOnError)
	for _, o := range DefaultOverrides() {
		require.NoError(t, o.Bind(flagSet))
	}
	f := flagSet.Lookup("generator-hostmetrics-workers")
	require.NotNil(t, f)
	require.Contains(t, f.Deprecated, "rate")
}

// TestCreateFlagInt64 pins the int64 flag type used by seed overrides: the
// flag is a real int64 (so a non-number is rejected) and takes negatives.
func TestCreateFlagInt64(t *testing.T) {
	flagSet := pflag.NewFlagSet("test", pflag.ContinueOnError)
	o := NewOverride("test.int64.seed", "an int64 override", int64(-1))
	flag := o.createFlag(flagSet)
	require.Equal(t, "int64", flag.Value.Type())

	require.Error(t, flagSet.Parse([]string{"--test-int64-seed=abc"}))
	require.NoError(t, flagSet.Parse([]string{"--test-int64-seed=-9"}))
	require.Equal(t, "-9", flag.Value.String())
}

// TestFlowSeedFlagIsInt64 keeps the flow seed flag the same type as
// FlowGeneratorConfig.Seed.
func TestFlowSeedFlagIsInt64(t *testing.T) {
	flagSet := pflag.NewFlagSet("test", pflag.ContinueOnError)
	for _, o := range DefaultOverrides() {
		if o.Field == "generator.flow.seed" {
			require.Equal(t, "int64", o.createFlag(flagSet).Value.Type())
			return
		}
	}
	t.Fatal("no generator.flow.seed override")
}

// TestTypeHelpListsEveryType keeps the --generator-type and --output-type help
// text in step with Validate: every type Validate accepts is listed.
func TestTypeHelpListsEveryType(t *testing.T) {
	for field, err := range map[string]error{
		"generator.type": (&Generator{Type: "no-such-type"}).Validate(),
		"output.type":    (&Output{Type: "no-such-type"}).Validate(),
	} {
		require.Error(t, err)
		_, accepted, ok := strings.Cut(err.Error(), "must be one of: ")
		require.True(t, ok, "unexpected Validate error: %v", err)
		var help string
		for _, o := range DefaultOverrides() {
			if o.Field == field {
				help = o.Usage
			}
		}
		_, listed, ok := strings.Cut(help, "One of: ")
		require.True(t, ok, "unexpected %s usage: %q", field, help)
		require.ElementsMatch(t, strings.Split(accepted, ", "), strings.Split(listed, "|"), field)
	}
}

// fieldChoices returns the "One of:" list in field's usage text.
func fieldChoices(t *testing.T, field string) []string {
	t.Helper()
	for _, o := range DefaultOverrides() {
		if o.Field == field {
			return o.Choices()
		}
	}
	t.Fatalf("no override for %s", field)
	return nil
}

// TestOverrideChoices pins that Choices reads the "One of:" or "One or more
// of:" list from an override's usage text, and returns nil for one without it.
func TestOverrideChoices(t *testing.T) {
	require.Equal(t, []string{"stdout", "file"}, fieldChoices(t, "logging.type"))
	require.Equal(t, []string{"random", "replay"}, fieldChoices(t, "generator.filegen.mode"))
	require.Equal(t, []string{"asm", "afm", "apm", "dns", "audit", "nginx-plus", "nginx-app-protect", "irules", "f5os"},
		fieldChoices(t, "generator.f5.enabledProducts"))
	os := fieldChoices(t, "generator.hostmetrics.os")
	require.Equal(t, "openbsd", os[len(os)-1], "text after the list is not a value")
	require.Nil(t, fieldChoices(t, "logging.file.path"))
}

// TestEverySeedKeyHasAnOverride pins that each environment.seed_config key is
// in the override table, which gives it its flag and environment variable.
func TestEverySeedKeyHasAnOverride(t *testing.T) {
	overrides := map[string]*Override{}
	for _, o := range DefaultOverrides() {
		overrides[o.Field] = o
	}
	typ := reflect.TypeFor[EnvironmentSeedConfig]()
	for i := range typ.NumField() {
		key, _, _ := strings.Cut(typ.Field(i).Tag.Get("yaml"), ",")
		field := "environment.seed_config." + key
		o := overrides[field]
		require.NotNil(t, o, "no override for %s, so it has no CLI flag", field)
		require.Equal(t, "environment-seed-config-"+strings.ReplaceAll(key, "_", "-"), o.Flag)
		require.Equal(t, "BLITZ_ENVIRONMENT_SEED_CONFIG_"+strings.ToUpper(key), o.Env)
		flag := o.createFlag(pflag.NewFlagSet("test", pflag.ContinueOnError))
		require.Equal(t, "int64", flag.Value.Type(), field)
	}
}

// TestOTLPGrpcTLSKeysAgree pins that the nested and the flattened key of a TLS
// setting, which share a flag, have one default and one help text.
func TestOTLPGrpcTLSKeysAgree(t *testing.T) {
	byFlag := map[string]*Override{}
	for _, o := range otlpGrpcTLSOverrides() {
		if first, ok := byFlag[o.Flag]; ok {
			require.Equal(t, first.Default, o.Default, o.Field)
			require.Equal(t, first.Usage, o.Usage, o.Field)
			require.Equal(t, first.Env, o.Env, o.Field)
			continue
		}
		byFlag[o.Flag] = o
	}
	require.Equal(t, false, byFlag["otlp-grpc-tls-insecure"].Default)
}
