"""Functions that make and open records."""

import ipaddress
import itertools
import math
from collections.abc import Mapping, Sequence
from typing import Any, TypeAlias, TypeVar

from google.protobuf.message import Message
from opentelemetry.proto.common.v1.common_pb2 import AnyValue, ArrayValue, KeyValue, KeyValueList
from opentelemetry.proto.logs.v1.logs_pb2 import LogRecord, ResourceLogs, ScopeLogs, SeverityNumber
from opentelemetry.proto.metrics.v1.metrics_pb2 import (
    AggregationTemporality,
    Gauge,
    Histogram,
    HistogramDataPoint,
    Metric,
    NumberDataPoint,
    ResourceMetrics,
    ScopeMetrics,
    Sum,
)
from opentelemetry.proto.resource.v1.resource_pb2 import Resource
from opentelemetry.proto.trace.v1.trace_pb2 import ResourceSpans, ScopeSpans, Span, Status

from blitz_plugin.proto.blitz.flow.v1.flow_pb2 import Attribute, FlowRecord, StringList
from blitz_plugin.proto.blitz.plugin.v1.plugin_pb2 import Record

TYPE_URL_PREFIX = "type.googleapis.com/"

Value: TypeAlias = "str | bool | int | float | bytes | Mapping[str, Value] | Sequence[Value]"
Attributes: TypeAlias = Mapping[str, Value]

# What fits in the packets that Blitz sends flows in. The message has room for more.
_FLOW_LIMITS = {
    "src_port": 0xFFFF,
    "dst_port": 0xFFFF,
    "protocol": 0xFF,
    "tos": 0xFF,
    "tcp_flags": 0xFF,
    "src_mask": 128,
    "dst_mask": 128,
}

_M = TypeVar("_M", bound=Message)


def type_url(message: type[Message]) -> str:
    """Return the signal type of a message class."""
    return TYPE_URL_PREFIX + message.DESCRIPTOR.full_name


LOGS = type_url(ResourceLogs)
METRICS = type_url(ResourceMetrics)
TRACES = type_url(ResourceSpans)
FLOWS = type_url(FlowRecord)


def record(message: Message) -> Record:
    """Return a record that holds a message of any type.

    Equal messages give the same bytes, whatever the order of a map in them.
    """
    result = Record()
    result.payload.Pack(message, deterministic=True)
    return result


def unpack(record: Record, message: type[_M]) -> _M:
    """Return the message in a record. It raises TypeError if the type is another."""
    result = message()
    # Unpack alone would ignore what is before the slash.
    if record.payload.type_url != type_url(message) or not record.payload.Unpack(result):
        raise TypeError(f"the record holds {record.payload.type_url!r}, not {type_url(message)!r}")
    return result


def log_record(
    body: Value,
    *,
    time_unix_nano: int,
    resource: Attributes,
    attributes: Attributes | None = None,
    severity_text: str = "",
    severity_number: "SeverityNumber | int" = 0,
    original: str = "",
    syslog_framed: bool = False,
) -> Record:
    """Return a log record.

    body is the raw line. If there also is a parsed form, body is that, a mapping,
    and original is the raw line. syslog_framed says that the line already has its
    syslog header.
    """
    attributes = dict(attributes or {})
    if original:
        attributes["log.record.original"] = original
    if syslog_framed:
        attributes["blitz.log.syslog_framed"] = True
    log = LogRecord(
        time_unix_nano=_time("time_unix_nano", time_unix_nano),
        body=_any_value(body),
        attributes=_key_values(attributes),
        severity_text=severity_text,
        severity_number=severity_number,  # type: ignore[arg-type]
    )
    return record(ResourceLogs(resource=_resource(resource), scope_logs=[ScopeLogs(log_records=[log])]))


def gauge(
    name: str,
    value: int | float,
    *,
    time_unix_nano: int,
    resource: Attributes,
    attributes: Attributes | None = None,
    unit: str = "",
    description: str = "",
) -> Record:
    """Return a data point of a gauge."""
    point = _number_point(value, time_unix_nano, 0, attributes)
    return _metric(
        Metric(name=name, unit=unit, description=description, gauge=Gauge(data_points=[point])), resource
    )


def counter(
    name: str,
    value: int | float,
    *,
    time_unix_nano: int,
    resource: Attributes,
    attributes: Attributes | None = None,
    start_time_unix_nano: int = 0,
    monotonic: bool = True,
    unit: str = "",
    description: str = "",
) -> Record:
    """Return a data point of a sum: the total so far, not the change.

    monotonic=False is for a sum that can also fall.
    """
    total = Sum(
        data_points=[_number_point(value, time_unix_nano, start_time_unix_nano, attributes)],
        aggregation_temporality=AggregationTemporality.AGGREGATION_TEMPORALITY_CUMULATIVE,
        is_monotonic=monotonic,
    )
    return _metric(Metric(name=name, unit=unit, description=description, sum=total), resource)


def histogram(
    name: str,
    *,
    bounds: Sequence[float],
    bucket_counts: Sequence[int],
    total: float,
    time_unix_nano: int,
    resource: Attributes,
    minimum: float | None = None,
    maximum: float | None = None,
    attributes: Attributes | None = None,
    start_time_unix_nano: int = 0,
    unit: str = "",
    description: str = "",
) -> Record:
    """Return a data point of a histogram, with totals so far.

    bounds rise and are finite. bucket_counts has one entry more: the last one counts
    what is over the highest bound. total is the sum of all measured values. minimum and maximum
    are the lowest and the highest of them, and may only be left out while nothing has
    been measured.
    """
    if len(bucket_counts) != len(bounds) + 1:
        raise ValueError(
            f"{len(bounds)} bounds need {len(bounds) + 1} bucket counts, not {len(bucket_counts)}"
        )
    rising = all(low < high for low, high in itertools.pairwise(bounds))
    if not rising or not all(math.isfinite(bound) for bound in bounds):
        raise ValueError("the bounds have to rise and be finite")
    count = sum(bucket_counts)
    if minimum is not None and maximum is not None:
        if not minimum <= maximum:  # NaN fails too.
            raise ValueError(f"the minimum cannot be {minimum} when the maximum is {maximum}")
    elif count:  # Blitz would drop the record.
        raise ValueError("a histogram with observations needs a minimum and a maximum")
    point = HistogramDataPoint(
        time_unix_nano=_time("time_unix_nano", time_unix_nano),
        start_time_unix_nano=_time("start_time_unix_nano", start_time_unix_nano),
        explicit_bounds=bounds,
        bucket_counts=bucket_counts,
        count=count,
        sum=total,
        min=minimum,
        max=maximum,
        attributes=_key_values(attributes or {}),
    )
    data = Histogram(
        data_points=[point],
        aggregation_temporality=AggregationTemporality.AGGREGATION_TEMPORALITY_CUMULATIVE,
    )
    return _metric(Metric(name=name, unit=unit, description=description, histogram=data), resource)


def span(
    name: str,
    *,
    trace_id: bytes,
    span_id: bytes,
    start_time_unix_nano: int,
    end_time_unix_nano: int,
    resource: Attributes,
    parent_span_id: bytes = b"",
    kind: "Span.SpanKind | int" = Span.SPAN_KIND_INTERNAL,
    attributes: Attributes | None = None,
    status_code: "Status.StatusCode | int" = Status.STATUS_CODE_UNSET,
    status_message: str = "",
) -> Record:
    """Return a span.

    A trace ID has 16 bytes and a span ID has 8, and neither is all zero. The first span
    of a trace has no parent_span_id.
    """
    if len(trace_id) != 16 or len(span_id) != 8 or len(parent_span_id) not in (0, 8):
        raise ValueError("a trace ID has 16 bytes and a span ID has 8")
    if not any(trace_id) or not any(span_id):
        raise ValueError("a trace ID or span ID cannot be all zero")
    if parent_span_id and not any(parent_span_id):
        raise ValueError("a parent span ID cannot be all zero, the first span of a trace has none")
    if kind not in Span.SpanKind.values():
        raise ValueError(f"there is no span kind {kind}")
    if status_code not in Status.StatusCode.values():
        raise ValueError(f"there is no status code {status_code}")
    data = Span(
        name=name,
        trace_id=trace_id,
        span_id=span_id,
        parent_span_id=parent_span_id,
        kind=kind or Span.SPAN_KIND_INTERNAL,  # type: ignore[arg-type]
        start_time_unix_nano=_time("start_time_unix_nano", start_time_unix_nano),
        end_time_unix_nano=_time("end_time_unix_nano", end_time_unix_nano),
        attributes=_key_values(attributes or {}),
        status=Status(code=status_code, message=status_message),  # type: ignore[arg-type]
    )
    return record(ResourceSpans(resource=_resource(resource), scope_spans=[ScopeSpans(spans=[data])]))


def flow(
    *,
    src_ip: str,
    dst_ip: str,
    time_unix_nano: int,
    start_time_unix_nano: int,
    end_time_unix_nano: int,
    resource: Attributes,
    attributes: Attributes | None = None,
    next_hop: str = "",
    exporter_ip: str = "",
    exporter_boot_time_unix_nano: int = 0,
    **numbers: int,
) -> Record:
    """Return a network flow.

    Addresses are text, such as "10.0.0.1". numbers are the other fields of
    blitz.flow.v1.FlowRecord, such as src_port, protocol, packets and bytes.

    exporter_boot_time_unix_nano is when the device at exporter_ip last booted. NetFlow
    v5/v9 and sFlow count their times from it. 0 means unknown, which counts from the
    launch of Blitz.
    """
    for name, limit in _FLOW_LIMITS.items():
        if numbers.get(name, 0) > limit:
            raise ValueError(f"{name} is at most {limit}, not {numbers[name]}")
    data = FlowRecord(
        src_ip=_address(src_ip),
        dst_ip=_address(dst_ip),
        next_hop=_address(next_hop),
        exporter_ip=_address(exporter_ip),
        attributes=_flow_attributes(attributes or {}),
        resource=_flow_attributes(_checked(resource)),
        **numbers,  # type: ignore[arg-type]
    )
    data.timestamp.FromNanoseconds(_time("time_unix_nano", time_unix_nano))
    data.start_time.FromNanoseconds(_time("start_time_unix_nano", start_time_unix_nano))
    data.end_time.FromNanoseconds(_time("end_time_unix_nano", end_time_unix_nano))
    if exporter_boot_time_unix_nano:
        data.exporter_boot_time.FromNanoseconds(
            _time("exporter_boot_time_unix_nano", exporter_boot_time_unix_nano)
        )
    return record(data)


def _time(name: str, value: int) -> int:
    if not 0 <= value < 1 << 63:
        raise ValueError(f"{name} has to be from 1970 to 2262, not {value}")
    return value


def _checked(resource: Attributes) -> Attributes:
    keys = ("host.name", "telemetry.source")
    missing = [key for key in keys if not (isinstance(value := resource.get(key), str) and value)]
    if missing:
        raise ValueError(f"the resource has no {' and no '.join(missing)}")
    return resource


def _resource(attributes: Attributes) -> Resource:
    return Resource(attributes=_key_values(_checked(attributes)))


def _number_point(
    value: int | float, time: int, start: int, attributes: Attributes | None
) -> NumberDataPoint:
    point = NumberDataPoint(
        time_unix_nano=_time("time_unix_nano", time),
        start_time_unix_nano=_time("start_time_unix_nano", start),
        attributes=_key_values(attributes or {}),
    )
    match value:
        case bool():  # Which is an int too.
            pass
        case int():
            point.as_int = value
            return point
        case float():
            point.as_double = value
            return point
    raise TypeError(f"the value of a metric has to be an int or a float, not {value!r}")


def _metric(metric: Metric, resource: Attributes) -> Record:
    return record(
        ResourceMetrics(resource=_resource(resource), scope_metrics=[ScopeMetrics(metrics=[metric])])
    )


def _key_values(attributes: Attributes) -> list[KeyValue]:
    """Convert attributes, sorted so that the same ones always make the same record.

    The other SDKs sort too, since not every language keeps the order of a map.
    """
    return [KeyValue(key=key, value=_any_value(attributes[key])) for key in sorted(attributes)]


def _any_value(value: Value) -> AnyValue:
    match value:
        case str():
            return AnyValue(string_value=value)
        case bool():  # Before int, because a bool is one.
            return AnyValue(bool_value=value)
        case int():
            return AnyValue(int_value=value)
        case float():
            return AnyValue(double_value=value)
        case bytes() | bytearray() | memoryview():
            return AnyValue(bytes_value=bytes(value))
        case Mapping():
            return AnyValue(kvlist_value=KeyValueList(values=_key_values(value)))
        case Sequence():
            return AnyValue(array_value=ArrayValue(values=[_any_value(item) for item in value]))
    raise TypeError(f"{value!r} cannot be sent: {type(value).__name__} has no form in OTLP")


def _flow_attributes(attributes: Attributes) -> list[Attribute]:
    result = []
    for item in _key_values(attributes):
        kind = item.value.WhichOneof("value")
        values = item.value.array_value.values
        if kind in ("string_value", "bool_value", "int_value", "double_value"):
            fields: dict[str, Any] = {kind: getattr(item.value, kind)}
        elif kind == "array_value" and all(value.HasField("string_value") for value in values):
            fields = {"string_list": StringList(values=[value.string_value for value in values])}
        else:
            raise TypeError(f"{attributes[item.key]!r} cannot be an attribute of a flow")
        result.append(Attribute(key=item.key, **fields))
    return result


def _address(text: str) -> bytes:
    return ipaddress.ip_address(text).packed if text else b""
