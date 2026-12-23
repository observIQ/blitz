from collections.abc import Callable
from typing import Any

import pytest
from google.protobuf.message import Message
from google.protobuf.struct_pb2 import Struct
from opentelemetry.proto.logs.v1.logs_pb2 import ResourceLogs
from opentelemetry.proto.metrics.v1.metrics_pb2 import ResourceMetrics
from opentelemetry.proto.trace.v1.trace_pb2 import ResourceSpans, Span, Status

import blitz_plugin as blitz

NAN = float("nan")
INF = float("inf")
RESOURCE = {"host.name": "web-01", "telemetry.source": "acme"}


def flow_record(**changes: Any) -> blitz.Record:
    fields: dict[str, Any] = {
        "src_ip": "",
        "dst_ip": "",
        "time_unix_nano": 1,
        "start_time_unix_nano": 1,
        "end_time_unix_nano": 1,
        "resource": RESOURCE,
    }
    return blitz.flow(**{**fields, **changes})


def attributes(items: Any) -> dict[str, Any]:
    return {item.key: item.value for item in items}


def test_type_urls() -> None:
    prefix = "type.googleapis.com/"
    assert blitz.LOGS == prefix + "opentelemetry.proto.logs.v1.ResourceLogs"
    assert blitz.METRICS == prefix + "opentelemetry.proto.metrics.v1.ResourceMetrics"
    assert blitz.TRACES == prefix + "opentelemetry.proto.trace.v1.ResourceSpans"
    assert blitz.FLOWS == prefix + "blitz.flow.v1.FlowRecord"
    assert blitz.type_url(Struct) == prefix + "google.protobuf.Struct"


def test_any_message_can_be_a_record() -> None:
    message = Struct()
    message.update({"rate": 5})
    record = blitz.record(message)
    assert record.payload.type_url == blitz.type_url(Struct)
    assert blitz.unpack(record, Struct) == message
    with pytest.raises(TypeError, match=r"Struct.*ResourceLogs"):
        blitz.unpack(record, ResourceLogs)
    record.payload.type_url = "example.com/google.protobuf.Struct"  # Another type, as for Blitz.
    with pytest.raises(TypeError, match=r"example\.com"):
        blitz.unpack(record, Struct)


@pytest.mark.parametrize(
    "pack",
    [
        lambda message: blitz.record(message).payload,
        # Blitz compares the bytes of an identity, since it does not know the type.
        lambda message: blitz.contribution(identities=[message]).identities[0],
    ],
    ids=["record", "identity"],
)
def test_the_order_of_a_map_does_not_matter(pack: Callable[[Message], Any]) -> None:
    keys = "abcdefghijkl"
    messages = [Struct(), Struct()]
    for message, order in zip(messages, (keys, reversed(keys)), strict=True):
        for key in order:
            message.fields[key].string_value = "x"
    assert messages[0] == messages[1]
    assert pack(messages[0]).value == pack(messages[1]).value


def test_log_record() -> None:
    record = blitz.log_record(
        "raw line",
        time_unix_nano=5,
        resource=RESOURCE,
        attributes={
            "text": "a",
            "yes": True,
            "whole": 3,
            "part": 0.5,
            "raw": b"\x00",
            "list": ["a", 1],
            "map": {"k": "v"},
        },
        severity_text="WARN",
        severity_number=13,
        syslog_framed=True,
    )
    assert record.payload.type_url == blitz.LOGS
    logs = blitz.unpack(record, ResourceLogs)
    assert {
        key: value.string_value for key, value in attributes(logs.resource.attributes).items()
    } == RESOURCE
    assert len(logs.scope_logs) == 1
    (log,) = logs.scope_logs[0].log_records
    assert (log.time_unix_nano, log.body.string_value, log.severity_text, log.severity_number) == (
        5,
        "raw line",
        "WARN",
        13,
    )
    got = attributes(log.attributes)
    assert got["text"].string_value == "a"
    assert got["yes"].WhichOneof("value") == "bool_value"
    assert got["whole"].int_value == 3
    assert got["part"].double_value == 0.5
    assert got["raw"].bytes_value == b"\x00"
    assert [item.WhichOneof("value") for item in got["list"].array_value.values] == [
        "string_value",
        "int_value",
    ]
    assert got["map"].kvlist_value.values[0].key == "k"
    assert got["blitz.log.syslog_framed"].bool_value
    assert "log.record.original" not in got


def test_attributes_are_in_the_order_of_their_keys() -> None:
    mixed: dict[str, Any] = {"b": 1, "a": {"d": 1, "\u00e9": 1, "c": 1}, "B": 1, "\U0001f600": 1, "\uffff": 1}
    keys = ["B", "a", "b", "\uffff", "\U0001f600"]
    record = blitz.log_record(
        mixed, original="x", time_unix_nano=5, resource={"z": 1, **RESOURCE}, attributes={"z": 1, "a": 1}
    )
    logs = blitz.unpack(record, ResourceLogs)
    (log,) = logs.scope_logs[0].log_records
    body = log.body.kvlist_value.values
    assert [item.key for item in body] == keys
    assert [item.key for item in body[1].value.kvlist_value.values] == ["c", "d", "\u00e9"]
    assert [item.key for item in log.attributes] == ["a", "log.record.original", "z"]
    assert [item.key for item in logs.resource.attributes] == ["host.name", "telemetry.source", "z"]
    flow = blitz.unpack(
        flow_record(attributes={"b": 1, "a": 1}, resource={"a": 1, **RESOURCE}), blitz.flow_pb2.FlowRecord
    )
    assert [item.key for item in flow.attributes] == ["a", "b"]
    assert [item.key for item in flow.resource] == ["a", "host.name", "telemetry.source"]


@pytest.mark.parametrize("raw", [bytearray(b"\x00a"), memoryview(b"\x00a")])
def test_every_kind_of_bytes(raw: Any) -> None:
    record = blitz.log_record(raw, time_unix_nano=5, resource=RESOURCE)
    assert blitz.unpack(record, ResourceLogs).scope_logs[0].log_records[0].body.bytes_value == b"\x00a"


def test_parsed_log_record() -> None:
    record = blitz.log_record({"user": "a"}, original="user=a", time_unix_nano=5, resource=RESOURCE)
    (log,) = blitz.unpack(record, ResourceLogs).scope_logs[0].log_records
    assert log.body.kvlist_value.values[0].value.string_value == "a"
    assert attributes(log.attributes)["log.record.original"].string_value == "user=a"
    assert len(log.attributes) == 1


def test_values_without_a_wire_form() -> None:
    with pytest.raises(TypeError, match="NoneType"):
        blitz.log_record(None, time_unix_nano=5, resource=RESOURCE)  # type: ignore[arg-type]


@pytest.mark.parametrize(
    "resource",
    [
        {},
        {"host.name": "a"},
        {"host.name": "", "telemetry.source": "a"},
        {"host.name": 5, "telemetry.source": "a"},
    ],
)
def test_the_resource_says_where_it_comes_from(resource: dict[str, Any]) -> None:
    with pytest.raises(ValueError, match=r"the resource has no (host\.name|telemetry\.source)"):
        blitz.log_record("a", time_unix_nano=5, resource=resource)
    with pytest.raises(ValueError, match="the resource has no"):
        flow_record(resource=resource)


@pytest.mark.parametrize("time", [-1, 1 << 63])
def test_times_are_from_1970_to_2262(time: int) -> None:
    start_and_end: dict[str, Any] = {"start_time_unix_nano": 5, "end_time_unix_nano": 5}
    ids: dict[str, Any] = {"trace_id": b"t" * 16, "span_id": b"s" * 8}
    buckets: dict[str, Any] = {"bounds": [], "bucket_counts": [0], "total": 0, "resource": RESOURCE}
    with pytest.raises(ValueError, match="time_unix_nano has to be from 1970 to 2262"):
        blitz.log_record("a", time_unix_nano=time, resource=RESOURCE)
    with pytest.raises(ValueError, match="time_unix_nano has to be from 1970 to 2262"):
        blitz.gauge("a", 1, time_unix_nano=time, resource=RESOURCE)
    with pytest.raises(ValueError, match="start_time_unix_nano has to be"):
        blitz.counter("a", 1, time_unix_nano=5, start_time_unix_nano=time, resource=RESOURCE)
    with pytest.raises(ValueError, match="time_unix_nano has to be from 1970 to 2262"):
        blitz.histogram("a", time_unix_nano=time, **buckets)
    with pytest.raises(ValueError, match="start_time_unix_nano has to be"):
        blitz.histogram("a", time_unix_nano=5, start_time_unix_nano=time, **buckets)
    for name in start_and_end:
        with pytest.raises(ValueError, match=f"{name} has to be from 1970 to 2262"):
            blitz.span("a", resource=RESOURCE, **ids, **{**start_and_end, name: time})
    for name in ("time_unix_nano", *start_and_end):
        with pytest.raises(ValueError, match=f"{name} has to be from 1970 to 2262"):
            flow_record(**{name: time})


@pytest.mark.parametrize("value", [True, "3", None])
def test_the_value_of_a_metric_is_a_number(value: Any) -> None:
    with pytest.raises(TypeError, match="the value of a metric has to be an int or a float"):
        blitz.gauge("a", value, time_unix_nano=5, resource=RESOURCE)


def metric(record: blitz.Record) -> Any:
    assert record.payload.type_url == blitz.METRICS
    metrics = blitz.unpack(record, ResourceMetrics)
    assert len(metrics.resource.attributes) == 2
    ((result,),) = (scope.metrics for scope in metrics.scope_metrics)
    return result


def test_gauge() -> None:
    got = metric(blitz.gauge("load", 0.5, time_unix_nano=5, resource=RESOURCE, unit="1", description="d"))
    assert (got.name, got.unit, got.description) == ("load", "1", "d")
    (point,) = got.gauge.data_points
    assert (point.as_double, point.time_unix_nano) == (0.5, 5)


def test_counter() -> None:
    got = metric(
        blitz.counter(
            "hits", 3, time_unix_nano=5, start_time_unix_nano=2, resource=RESOURCE, attributes={"path": "/"}
        )
    )
    assert got.sum.is_monotonic
    assert got.sum.aggregation_temporality == 2  # cumulative
    (point,) = got.sum.data_points
    assert (point.as_int, point.time_unix_nano, point.start_time_unix_nano) == (3, 5, 2)
    assert point.attributes[0].value.string_value == "/"
    falling = metric(blitz.counter("open", 3, time_unix_nano=5, resource=RESOURCE, monotonic=False))
    assert falling.HasField("sum") and not falling.sum.is_monotonic


def test_histogram() -> None:
    got = metric(
        blitz.histogram(
            "time",
            bounds=[1, 5],
            bucket_counts=[2, 0, 1],
            total=9.5,
            minimum=0.5,
            maximum=8,
            time_unix_nano=5,
            resource=RESOURCE,
        )
    )
    assert got.histogram.aggregation_temporality == 2
    (point,) = got.histogram.data_points
    assert (list(point.explicit_bounds), list(point.bucket_counts)) == ([1, 5], [2, 0, 1])
    assert (point.count, point.sum, point.min, point.max) == (3, 9.5, 0.5, 8)


@pytest.mark.parametrize(
    ("bounds", "counts"),
    [
        ([1, 5], [1, 1]),
        ([5, 5], [1, 1, 1]),
        ([5, 1], [1, 1, 1]),
        ([1, NAN], [1, 1, 1]),
        ([NAN], [1, 1]),
        ([1, INF], [1, 1, 1]),
        ([-INF, 1], [1, 1, 1]),
    ],
)
def test_histogram_buckets_have_to_fit(bounds: list[float], counts: list[int]) -> None:
    with pytest.raises(ValueError, match="bound"):
        blitz.histogram(
            "t", bounds=bounds, bucket_counts=counts, total=1, time_unix_nano=5, resource=RESOURCE
        )


@pytest.mark.parametrize("given", [{}, {"minimum": 1.0}, {"maximum": 1.0}])
def test_a_histogram_with_observations_needs_min_and_max(given: dict[str, float]) -> None:
    fields: dict[str, Any] = {"bounds": [1], "total": 1, "time_unix_nano": 5, "resource": RESOURCE, **given}
    with pytest.raises(ValueError, match="a histogram with observations needs a minimum and a maximum"):
        blitz.histogram("t", bucket_counts=[0, 1], **fields)
    (point,) = metric(blitz.histogram("t", bucket_counts=[0, 0], **fields)).histogram.data_points
    assert (point.HasField("min"), point.HasField("max")) == ("minimum" in given, "maximum" in given)


@pytest.mark.parametrize(("low", "high"), [(2, 1), (NAN, 1), (1, NAN)])
def test_the_minimum_is_not_over_the_maximum(low: float, high: float) -> None:
    with pytest.raises(ValueError, match=f"the minimum cannot be {low} when the maximum is {high}"):
        blitz.histogram(
            "t",
            bounds=[],
            bucket_counts=[1],
            total=1,
            minimum=low,
            maximum=high,
            time_unix_nano=5,
            resource=RESOURCE,
        )


@pytest.mark.parametrize(("field", "what"), [("kind", "span kind"), ("status_code", "status code")])
def test_blitz_knows_the_numbers_of_a_span(field: str, what: str) -> None:
    fields: dict[str, Any] = {"trace_id": b"t" * 16, "span_id": b"s" * 8, "resource": RESOURCE, field: 99}
    with pytest.raises(ValueError, match=f"there is no {what} 99"):
        blitz.span("a", start_time_unix_nano=1, end_time_unix_nano=2, **fields)


def test_span() -> None:
    record = blitz.span(
        "GET /",
        trace_id=b"t" * 16,
        span_id=b"s" * 8,
        parent_span_id=b"p" * 8,
        start_time_unix_nano=1,
        end_time_unix_nano=2,
        resource=RESOURCE,
        kind=Span.SPAN_KIND_SERVER,
        attributes={"http.request.method": "GET"},
        status_code=Status.STATUS_CODE_ERROR,
        status_message="no",
    )
    assert record.payload.type_url == blitz.TRACES
    spans = blitz.unpack(record, ResourceSpans)
    assert len(spans.resource.attributes) == 2
    (got,) = spans.scope_spans[0].spans
    assert (got.name, got.trace_id, got.span_id, got.parent_span_id) == (
        "GET /",
        b"t" * 16,
        b"s" * 8,
        b"p" * 8,
    )
    assert (got.start_time_unix_nano, got.end_time_unix_nano, got.kind) == (1, 2, Span.SPAN_KIND_SERVER)
    assert (got.status.code, got.status.message, len(got.attributes)) == (Status.STATUS_CODE_ERROR, "no", 1)


def test_a_span_without_a_kind_is_internal() -> None:
    record = blitz.span(
        "a",
        trace_id=b"t" * 16,
        span_id=b"s" * 8,
        start_time_unix_nano=1,
        end_time_unix_nano=2,
        resource=RESOURCE,
        kind=Span.SPAN_KIND_UNSPECIFIED,
    )
    (got,) = blitz.unpack(record, ResourceSpans).scope_spans[0].spans
    assert got.kind == Span.SPAN_KIND_INTERNAL


@pytest.mark.parametrize("ids", [(b"t", b"s" * 8, b""), (b"t" * 16, b"s", b""), (b"t" * 16, b"s" * 8, b"p")])
def test_span_ids_have_a_fixed_length(ids: tuple[bytes, bytes, bytes]) -> None:
    with pytest.raises(ValueError, match="16 bytes"):
        blitz.span(
            "a",
            trace_id=ids[0],
            span_id=ids[1],
            parent_span_id=ids[2],
            start_time_unix_nano=1,
            end_time_unix_nano=2,
            resource=RESOURCE,
        )


@pytest.mark.parametrize("field", ["trace_id", "span_id", "parent_span_id"])
def test_span_ids_are_not_all_zero(field: str) -> None:
    ids: dict[str, Any] = {"trace_id": b"t" * 16, "span_id": b"s" * 8, "parent_span_id": b"p" * 8}
    ids[field] = bytes(len(ids[field]))
    with pytest.raises(ValueError, match="cannot be all zero"):
        blitz.span("a", start_time_unix_nano=1, end_time_unix_nano=2, resource=RESOURCE, **ids)


def test_flow() -> None:
    record = blitz.flow(
        src_ip="10.0.0.1",
        dst_ip="2001:db8::1",
        exporter_ip="10.0.0.254",
        src_port=443,
        protocol=6,
        packets=3,
        bytes=1 << 40,
        time_unix_nano=1_000_000_003,
        start_time_unix_nano=1,
        end_time_unix_nano=2,
        resource={**RESOURCE, "host.ip": ["10.0.0.254"]},
        attributes={"yes": True, "whole": 3, "part": 0.5},
    )
    assert record.payload.type_url == blitz.FLOWS
    got = blitz.unpack(record, blitz.flow_pb2.FlowRecord)
    assert (got.src_ip, len(got.dst_ip), got.next_hop) == (b"\x0a\x00\x00\x01", 16, b"")
    assert (got.exporter_ip, got.src_port, got.protocol, got.packets, got.bytes) == (
        b"\x0a\x00\x00\xfe",
        443,
        6,
        3,
        1 << 40,
    )
    assert (got.timestamp.seconds, got.timestamp.nanos) == (1, 3)
    assert (got.start_time.nanos, got.end_time.nanos) == (1, 2)
    assert not got.HasField("exporter_boot_time")  # which means unknown
    assert {item.key: item.WhichOneof("value") for item in got.attributes} == {
        "yes": "bool_value",
        "whole": "int_value",
        "part": "double_value",
    }
    assert list(got.resource[0].string_list.values) == ["10.0.0.254"]
    with pytest.raises(TypeError, match="attribute of a flow"):
        flow_record(attributes={"list": [1]})
    with pytest.raises(TypeError, match="attribute of a flow"):
        flow_record(attributes={"raw": b"a"})


def test_flow_of_an_exporter_that_booted() -> None:
    record = flow_record(exporter_boot_time_unix_nano=5)
    got = blitz.unpack(record, blitz.flow_pb2.FlowRecord)
    assert got.exporter_boot_time.nanos == 5
    with pytest.raises(ValueError, match="exporter_boot_time_unix_nano has to be from 1970"):
        flow_record(exporter_boot_time_unix_nano=-1)


@pytest.mark.parametrize(
    ("field", "limit"),
    [
        ("src_port", 65535),
        ("dst_port", 65535),
        ("protocol", 255),
        ("tos", 255),
        ("tcp_flags", 255),
        ("src_mask", 128),
        ("dst_mask", 128),
    ],
)
def test_flow_numbers_have_the_size_of_the_wire(field: str, limit: int) -> None:
    got = blitz.unpack(flow_record(**{field: limit}), blitz.flow_pb2.FlowRecord)
    assert getattr(got, field) == limit
    with pytest.raises(ValueError, match=f"{field} is at most {limit}, not {limit + 1}"):
        flow_record(**{field: limit + 1})
