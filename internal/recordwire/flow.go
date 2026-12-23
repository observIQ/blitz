package recordwire

import (
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"slices"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/otlptext"
	flowv1 "github.com/observiq/blitz/proto/blitz/flow/v1"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// maxPrefix is the longest prefix length, that of an IPv6 address.
const maxPrefix = 128

// EncodeFlow converts a flow record. The attributes of a flow have fewer kinds of
// values than OTLP: other values travel as text, a map or a mixed list as JSON and
// bytes in base64.
func EncodeFlow(rec embed.FlowRecord) (*pluginv1.Record, error) {
	var errs []error
	ip := func(field string, ip net.IP) []byte {
		if v4 := ip.To4(); v4 != nil {
			return v4
		}
		errs = append(errs, checkIP(field, ip))
		return ip
	}
	flow := &flowv1.FlowRecord{
		SrcIp:            ip("src_ip", rec.SrcIP),
		DstIp:            ip("dst_ip", rec.DstIP),
		SrcPort:          uint32(rec.SrcPort),
		DstPort:          uint32(rec.DstPort),
		Protocol:         uint32(rec.Protocol),
		Tos:              uint32(rec.TOS),
		TcpFlags:         uint32(rec.TCPFlags),
		NextHop:          ip("next_hop", rec.NextHop),
		InputIface:       rec.InputIface,
		OutputIface:      rec.OutputIface,
		Packets:          rec.Packets,
		Bytes:            rec.Bytes,
		StartTime:        encodeTime(rec.StartTime),
		EndTime:          encodeTime(rec.EndTime),
		SrcAs:            rec.SrcAS,
		DstAs:            rec.DstAS,
		SrcMask:          uint32(rec.SrcMask),
		DstMask:          uint32(rec.DstMask),
		ExporterIp:       ip("exporter_ip", rec.ExporterIP),
		SamplingRate:     rec.SamplingRate,
		ExporterBootTime: encodeTime(rec.ExporterBootTime),
		Timestamp:        encodeTime(rec.Metadata.Timestamp),
		Attributes:       encodeFlowAttributes(rec.Metadata.Attributes),
		Resource:         encodeFlowAttributes(rec.Metadata.Resource),
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return pack(FlowsURL, flow)
}

// DecodeFlow converts a record of type FlowsURL.
func DecodeFlow(rec *pluginv1.Record) (embed.FlowRecord, error) {
	var flow flowv1.FlowRecord
	if err := unpack(rec, FlowsURL, &flow); err != nil {
		return embed.FlowRecord{}, err
	}
	var errs []error
	ip := func(field string, b []byte) net.IP {
		errs = append(errs, checkIP(field, b))
		return b
	}
	number := func(field string, v, limit uint32) uint32 {
		if v > limit {
			errs = append(errs, fmt.Errorf("%s is %d, and the largest value is %d", field, v, limit))
		}
		return v
	}
	moment := func(field string, ts *timestamppb.Timestamp) time.Time {
		if ts == nil {
			return time.Time{}
		}
		if err := ts.CheckValid(); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", field, err))
		}
		return ts.AsTime().Local() // The zone every other native record has.
	}
	// #nosec G115 -- number checks the range of each narrowed field
	out := embed.FlowRecord{
		SrcIP:            ip("src_ip", flow.GetSrcIp()),
		DstIP:            ip("dst_ip", flow.GetDstIp()),
		SrcPort:          uint16(number("src_port", flow.GetSrcPort(), math.MaxUint16)),
		DstPort:          uint16(number("dst_port", flow.GetDstPort(), math.MaxUint16)),
		Protocol:         uint8(number("protocol", flow.GetProtocol(), math.MaxUint8)),
		TOS:              uint8(number("tos", flow.GetTos(), math.MaxUint8)),
		TCPFlags:         uint8(number("tcp_flags", flow.GetTcpFlags(), math.MaxUint8)),
		NextHop:          ip("next_hop", flow.GetNextHop()),
		InputIface:       flow.GetInputIface(),
		OutputIface:      flow.GetOutputIface(),
		Packets:          flow.GetPackets(),
		Bytes:            flow.GetBytes(),
		StartTime:        moment("start_time", flow.GetStartTime()),
		EndTime:          moment("end_time", flow.GetEndTime()),
		SrcAS:            flow.GetSrcAs(),
		DstAS:            flow.GetDstAs(),
		SrcMask:          uint8(number("src_mask", flow.GetSrcMask(), maxPrefix)),
		DstMask:          uint8(number("dst_mask", flow.GetDstMask(), maxPrefix)),
		ExporterIP:       ip("exporter_ip", flow.GetExporterIp()),
		SamplingRate:     flow.GetSamplingRate(),
		ExporterBootTime: moment("exporter_boot_time", flow.GetExporterBootTime()),
		Metadata: embed.FlowRecordMetadata{
			Timestamp:  moment("timestamp", flow.GetTimestamp()),
			Attributes: decodeFlowAttributes(flow.GetAttributes()),
			Resource:   decodeFlowAttributes(flow.GetResource()),
		},
	}
	if err := errors.Join(errs...); err != nil {
		return embed.FlowRecord{}, err
	}
	return out, nil
}

func checkIP(field string, ip []byte) error {
	switch len(ip) {
	case 0, net.IPv4len, net.IPv6len:
		return nil
	}
	return fmt.Errorf("%s has %d bytes, which is no IP address", field, len(ip))
}

func encodeTime(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}

func encodeFlowAttributes(m map[string]any) []*flowv1.Attribute {
	attributes := make([]*flowv1.Attribute, 0, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		a := &flowv1.Attribute{Key: otlptext.Valid(k)}
		switch v := plain(m[k]).(type) {
		case nil:
		case string:
			a.Value = &flowv1.Attribute_StringValue{StringValue: otlptext.Valid(v)}
		case bool:
			a.Value = &flowv1.Attribute_BoolValue{BoolValue: v}
		case int64:
			a.Value = &flowv1.Attribute_IntValue{IntValue: v}
		case float64:
			a.Value = &flowv1.Attribute_DoubleValue{DoubleValue: v}
		case []string:
			texts := make([]string, len(v))
			for i, s := range v {
				texts[i] = otlptext.Valid(s)
			}
			a.Value = &flowv1.Attribute_StringList{StringList: &flowv1.StringList{Values: texts}}
		case []byte:
			a.Value = &flowv1.Attribute_StringValue{StringValue: base64.StdEncoding.EncodeToString(v)}
		default:
			a.Value = &flowv1.Attribute_StringValue{StringValue: jsonText(v)}
		}
		attributes = append(attributes, a)
	}
	return attributes
}

func decodeFlowAttributes(attributes []*flowv1.Attribute) map[string]any {
	if len(attributes) == 0 {
		return nil
	}
	m := make(map[string]any, len(attributes))
	for _, a := range attributes {
		var value any
		switch v := a.GetValue().(type) {
		case *flowv1.Attribute_StringValue:
			value = v.StringValue
		case *flowv1.Attribute_BoolValue:
			value = v.BoolValue
		case *flowv1.Attribute_IntValue:
			value = v.IntValue
		case *flowv1.Attribute_DoubleValue:
			value = v.DoubleValue
		case *flowv1.Attribute_StringList:
			value = append([]string{}, v.StringList.GetValues()...)
		}
		m[a.GetKey()] = value
	}
	return m
}
