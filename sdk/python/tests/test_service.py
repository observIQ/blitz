import threading
from collections.abc import Callable, Iterable, Iterator
from datetime import UTC, datetime
from typing import Any

import grpc
import pytest
from conftest import Client, environment_context, eventually, initialize_request, tick
from google.protobuf.struct_pb2 import Struct

import blitz_plugin as blitz
from blitz_plugin import plugin_pb2 as pb
from blitz_plugin._service import MAX_RECORDS_SIZE, Service, _CallEndedError, _checked, _Gate

Connect = Callable[[blitz.Plugin], Client]
STRUCT = blitz.type_url(Struct)


def record(text: str = "") -> blitz.Record:
    message = Struct()
    message.fields["text"].string_value = text
    return blitz.record(message)


def text(record: blitz.Record) -> str:
    return blitz.unpack(record, Struct).fields["text"].string_value


class Producer(blitz.Plugin):
    name = "producer"
    produces = (STRUCT,)

    def __init__(self, produce: Callable[["Producer", blitz.Tick], Any] = lambda *_: []) -> None:
        self.make = produce

    def produce(self, tick: blitz.Tick) -> Iterable[blitz.Record]:
        made: Iterable[blitz.Record] = self.make(self, tick)
        return made


def fails(call: Callable[[], Any], code: grpc.StatusCode, message: str) -> None:
    with pytest.raises(grpc.RpcError) as caught:
        call()
    assert (caught.value.code(), message in caught.value.details()) == (code, True), caught.value.details()


def test_what_a_plugin_is_told(connect: Connect) -> None:
    plugin = Producer()
    with pytest.raises(RuntimeError, match="before initialize"):
        _ = plugin.config
    client = connect(plugin)
    request = initialize_request(
        -(2**63), whole=4, part=0.5, big=2.0**60, text="a", yes=True, none=None, list=[1, "b"], map={"k": 2}
    )
    identity = Struct()
    identity.update({"serial": "x"})
    request.environment_context.extra_identities.add().Pack(identity)
    request.environment_context.extra_identities.add(
        type_url="type.googleapis.com/acme.v1.Unknown", value=b"\x00"
    )
    request.environment_context.extra_identities.add(type_url="example.com/google.protobuf.Struct")
    request.environment_context.instance = "a"
    request.environment_context.peer_instances.extend(["b", "c"])
    client.Initialize(request)
    assert plugin.config == {
        "whole": 4,
        "part": 0.5,
        "big": 2.0**60,
        "text": "a",
        "yes": True,
        "none": None,
        "list": [1, "b"],
        "map": {"k": 2},
    }
    assert isinstance(plugin.config["whole"], int) and isinstance(plugin.config["big"], float)
    assert plugin.seed == -(2**63)
    assert [system.hostname for system in plugin.environment.systems] == ["web-01", "web-02", "db-01"]
    assert (plugin.snapshot.revision, plugin.snapshot.instance, plugin.snapshot.peers) == (1, "a", ("b", "c"))
    assert plugin.snapshot.identities(Struct) == [identity]


def test_environment_change(connect: Connect) -> None:
    seen = []

    class Watcher(Producer):
        def environment_changed(self) -> None:
            seen.append(self.environment.systems[0].hostname)

    plugin = Watcher()
    client = connect(plugin)
    change = pb.OnEnvironmentChangeRequest(environment_context=environment_context("new-01", revision=2))
    fails(lambda: client.OnEnvironmentChange(change), grpc.StatusCode.FAILED_PRECONDITION, "not initialized")
    client.Initialize(initialize_request())
    client.OnEnvironmentChange(change)
    assert (seen, plugin.snapshot.revision) == (["new-01"], 2)
    change.environment_context.environment.schema_version = 2
    fails(lambda: client.OnEnvironmentChange(change), grpc.StatusCode.FAILED_PRECONDITION, "schema version 2")
    assert plugin.snapshot.revision == 2


@pytest.mark.parametrize("version", [0, 2])
def test_unknown_environment_schema(connect: Connect, version: int) -> None:
    client = connect(Producer())
    request = initialize_request()
    request.environment_context.environment.schema_version = version
    fails(
        lambda: client.Initialize(request), grpc.StatusCode.FAILED_PRECONDITION, f"schema version {version}"
    )


def test_initialize_runs_once(connect: Connect) -> None:
    client = connect(Producer())
    client.Initialize(initialize_request())
    fails(lambda: client.Initialize(initialize_request()), grpc.StatusCode.FAILED_PRECONDITION, "already")


def test_a_wrong_configuration(connect: Connect) -> None:
    class Strict(Producer):
        def initialize(self) -> None:
            if "site" not in self.config:
                raise blitz.ConfigError("set site to the name of the hospital")

    client = connect(Strict())
    fails(
        lambda: client.Initialize(initialize_request()),
        grpc.StatusCode.INVALID_ARGUMENT,
        "set site to the name",
    )
    fails(lambda: client.records(tick()), grpc.StatusCode.FAILED_PRECONDITION, "not initialized")
    client.Initialize(initialize_request(site="north"))


@pytest.mark.parametrize(
    ("error", "code", "message"),
    [
        (blitz.RetryableError("try later"), grpc.StatusCode.UNAVAILABLE, "try later"),
        (blitz.PluginError("broken"), grpc.StatusCode.INTERNAL, "broken"),
        (
            blitz.PluginError("denied", grpc.StatusCode.PERMISSION_DENIED),
            grpc.StatusCode.PERMISSION_DENIED,
            "denied",
        ),
        (KeyError("site"), grpc.StatusCode.INTERNAL, "KeyError: 'site'"),
        (OSError("caf\u00e9 \ud800"), grpc.StatusCode.INTERNAL, "OSError: caf\u00e9 \\ud800"),
        (SystemExit(2), grpc.StatusCode.INTERNAL, "SystemExit: 2"),
    ],
)
def test_errors_and_the_records_before_them(
    connect: Connect, error: BaseException, code: grpc.StatusCode, message: str
) -> None:
    def produce(plugin: Producer, tick: blitz.Tick) -> Iterator[blitz.Record]:
        yield record("before")
        raise error

    client = connect(Producer(produce))
    client.Initialize(initialize_request())
    got: list[blitz.Record] = []

    def read() -> None:
        for part in client.Generate(tick()):
            got.extend(part.records)

    fails(read, code, message)
    assert [text(item) for item in got] == ["before"]


def test_a_tick(connect: Connect) -> None:
    ticks = []

    def produce(plugin: Producer, tick: blitz.Tick) -> list[blitz.Record]:
        ticks.append(tick)
        return [record(str(tick.random.uint64())) for _ in range(2)]

    client = connect(Producer(produce))
    client.Initialize(initialize_request(seed=-3))
    got = client.records(tick(5))
    want = blitz.Random.derive(-3, 5)
    assert [text(item) for item in got] == [str(want.uint64()), str(want.uint64())]
    assert (ticks[0].index, ticks[0].time_unix_nano) == (5, 1_700_000_000_123_456_794)
    assert ticks[0].time == datetime(2023, 11, 14, 22, 13, 20, 123456, UTC)
    # A plugin that starts at this tick, as after a crash, gives the same.
    restarted = connect(Producer(produce))
    restarted.Initialize(initialize_request(seed=-3))
    assert restarted.records(tick(5)) == got
    assert restarted.records(tick(6)) != got


def test_a_tick_without_records(connect: Connect) -> None:
    client = connect(Producer())
    client.Initialize(initialize_request())
    assert list(client.Generate(tick())) == []


@pytest.mark.parametrize(
    ("made", "message"),
    [
        (None, "returned None"),
        ([Struct()], "gave a Struct"),
        (
            [blitz.record(pb.StopRequest())],
            "undeclared type 'type.googleapis.com/blitz.plugin.v1.StopRequest'",
        ),
        ([record("x" * MAX_RECORDS_SIZE)], "below 4 MiB"),
    ],
)
def test_wrong_records(connect: Connect, made: Any, message: str) -> None:
    client = connect(Producer(lambda *_: made))
    client.Initialize(initialize_request())
    fails(lambda: client.records(tick()), grpc.StatusCode.INTERNAL, message)


def test_a_large_tick_is_split(connect: Connect) -> None:
    made = [record(str(index) + "x" * 700_000) for index in range(14)]
    client = connect(Producer(lambda *_: made))
    client.Initialize(initialize_request())
    parts = list(client.Generate(tick()))
    assert [item for part in parts for item in part.records] == made
    assert len(parts) == 3
    assert max(part.ByteSize() for part in parts) < 4 << 20


def test_blitz_can_end_a_tick_early(connect: Connect) -> None:
    closed = threading.Event()

    def produce(plugin: Producer, tick: blitz.Tick) -> Iterator[blitz.Record]:
        try:
            while True:
                yield record("x" * 1_000_000)
        finally:
            closed.set()

    client = connect(Producer(produce))
    client.Initialize(initialize_request())
    stream = client.Generate(tick())
    next(stream)
    stream.cancel()
    assert closed.wait(20)
    client.Generate(tick(1)).cancel()


def test_a_call_waits_for_one_that_was_given_up_on(connect: Connect) -> None:
    release, entered = threading.Event(), threading.Event()
    seen: list[bool] = []

    def produce(plugin: Producer, tick: blitz.Tick) -> list[blitz.Record]:
        if tick.index == 0:
            assert not tick.cancelled
            entered.set()
            eventually(lambda: tick.cancelled, "the tick is cancelled")
            seen.append(tick.cancelled)
            release.wait(20)
        return [record(str(tick.index))]

    client = connect(Producer(produce))
    client.Initialize(initialize_request())
    first = client.Generate(tick())
    assert entered.wait(20)
    first.cancel()
    eventually(lambda: seen, "the plugin has noticed")
    # One that is given up on while it waits does not get a turn.
    fails(lambda: list(client.Generate(tick(1), timeout=0.2)), grpc.StatusCode.DEADLINE_EXCEEDED, "")
    change = pb.OnEnvironmentChangeRequest(environment_context=environment_context())
    fails(lambda: client.OnEnvironmentChange(change, timeout=0.2), grpc.StatusCode.DEADLINE_EXCEEDED, "")
    threading.Timer(0.2, release.set).start()
    assert text(client.records(tick(2))[0]) == "2"


class FakeContext:
    """Stands in for the context of a call that Blitz gives up on."""

    def __init__(self) -> None:
        self.active = True
        self.callbacks: list[Callable[[], None]] = []

    def is_active(self) -> bool:
        return self.active

    def add_callback(self, callback: Callable[[], None]) -> bool:
        self.callbacks.append(callback)
        return True

    def give_up(self) -> None:
        self.active = False
        for callback in self.callbacks:
            callback()


def test_a_call_that_blitz_gave_up_on_gets_no_turn() -> None:
    gate, context, refused = _Gate(), FakeContext(), threading.Event()

    def wait() -> None:
        with pytest.raises(_CallEndedError):
            with gate.enter("output", context):
                pass
        refused.set()

    with gate.enter("output", FakeContext()):
        thread = threading.Thread(target=wait)
        thread.start()
        eventually(lambda: context.callbacks, "the second call waits")
        assert not refused.wait(0.1)
        context.give_up()
        assert refused.wait(20), "it does not hold its thread until the first call ends"
        thread.join()
    refused.clear()
    wait()
    assert refused.is_set(), "a free place makes no difference"


def test_giving_up_is_not_an_error_in_the_log(connect: Connect, caplog: pytest.LogCaptureFixture) -> None:
    ended = threading.Event()

    def produce(plugin: Producer, tick: blitz.Tick) -> Iterator[blitz.Record]:
        if tick.index == 0:
            eventually(lambda: tick.cancelled, "the tick is cancelled")
            ended.set()
        yield record()

    client = connect(Producer(produce))
    client.Initialize(initialize_request())
    # The first one runs, and the second one waits for it.
    streams = [client.Generate(tick()) for _ in range(2)]
    fails(lambda: client.records(tick(), timeout=0.2), grpc.StatusCode.DEADLINE_EXCEEDED, "")
    for stream in streams:
        stream.cancel()
    assert ended.wait(20)
    assert len(client.records(tick(1))) == 1
    assert caplog.records == []


def test_a_plugins_cleanup_does_not_wait_for_the_garbage_collector() -> None:
    closed = []

    def produce() -> Iterator[blitz.Record]:
        try:
            yield record()
        finally:
            closed.append(True)

    with pytest.raises(ValueError, match="undeclared") as caught:
        list(_checked(produce(), "produce", ()))
    assert closed, f"{caught} still holds on to the generator"


def test_a_canceled_tick_ends_at_the_next_record(connect: Connect) -> None:
    entered, closed = threading.Event(), threading.Event()
    made = []

    def produce(plugin: Producer, tick: blitz.Tick) -> Iterator[blitz.Record]:
        entered.set()
        eventually(lambda: tick.cancelled, "the tick is cancelled")
        try:
            for index in range(100):
                made.append(index)
                yield record()
        finally:
            closed.set()

    client = connect(Producer(produce))
    client.Initialize(initialize_request())
    stream = client.Generate(tick())
    assert entered.wait(20)
    stream.cancel()
    assert closed.wait(20)
    assert made == [0]


def test_an_environment_change_runs_alone(connect: Connect) -> None:
    entered, release, changing = threading.Event(), threading.Event(), threading.Event()
    order: list[str] = []

    class Slow(Producer):
        def produce(self, tick: blitz.Tick) -> Iterator[blitz.Record]:
            entered.set()
            release.wait(20)
            order.append(f"tick {tick.index} with {self.environment.systems[0].hostname}")
            yield record()

        def environment_changed(self) -> None:
            order.append("change")
            changing.set()

    client = connect(Slow())
    client.Initialize(initialize_request())
    first = client.Generate(tick())
    assert entered.wait(20)
    changed = client._stub.OnEnvironmentChange.future(
        pb.OnEnvironmentChangeRequest(environment_context=environment_context("new-01")), timeout=20
    )
    assert not changing.wait(0.2)
    release.set()
    list(first)
    changed.result()
    client.records(tick(1))
    assert order == ["tick 0 with web-01", "change", "tick 1 with new-01"]


class Output(blitz.Plugin):
    name = "output"
    delivers = (STRUCT,)

    def __init__(self) -> None:
        self.delivered: list[str] = []

    def deliver(self, batch: blitz.Batch) -> None:
        assert not batch.cancelled
        for index in range(len(batch) - 1, -1, -1):
            if text(batch.records[index]) == "":
                batch.reject(index, "it is empty")
        self.delivered.extend(text(item) for item in batch if text(item))


def test_deliver(connect: Connect) -> None:
    plugin = Output()
    client = connect(plugin)
    batch = pb.ConsumeRequest(records=[record("a"), record(), record("b"), record()])
    fails(lambda: client.Consume(batch), grpc.StatusCode.FAILED_PRECONDITION, "not initialized")
    client.Initialize(initialize_request())
    assert list(client.Consume(batch).rejected) == [
        pb.RejectedRecord(index=1, reason="it is empty"),
        pb.RejectedRecord(index=3, reason="it is empty"),
    ]
    assert plugin.delivered == ["a", "b"]
    for index in (-1, 4):
        with pytest.raises(IndexError):
            blitz.Batch(batch, lambda: True).reject(index, "")


@pytest.mark.parametrize(
    ("reason", "sent"),
    [
        ("the server says \udce9", "the server says \\udce9"),
        (OSError(2, "no such pump"), "[Errno 2] no such pump"),
    ],
)
def test_every_reason_arrives(connect: Connect, reason: Any, sent: str) -> None:
    """The batch is delivered by then, so the answer must not fail."""

    class Rejects(Output):
        def deliver(self, batch: blitz.Batch) -> None:
            batch.reject(0, reason)

    client = connect(Rejects())
    client.Initialize(initialize_request())
    batch = pb.ConsumeRequest(records=[record("a")])
    assert list(client.Consume(batch).rejected) == [pb.RejectedRecord(index=0, reason=sent)]


def test_a_position_is_a_whole_number() -> None:
    position: Any = 0.0
    with pytest.raises(TypeError):
        blitz.Batch(pb.ConsumeRequest(records=[record("a")]), lambda: True).reject(position, "")


def test_capabilities_do_not_wait_for_each_other(connect: Connect) -> None:
    delivering, release = threading.Event(), threading.Event()

    class Both(Producer):
        delivers = (STRUCT,)

        def deliver(self, batch: blitz.Batch) -> None:
            delivering.set()
            release.wait(20)

    client = connect(Both(lambda *_: [record("a")]))
    client.Initialize(initialize_request())
    pending = client._stub.Consume.future(pb.ConsumeRequest(records=[record()]), timeout=20)
    assert delivering.wait(20)
    assert len(client.records(tick())) == 1
    assert not pending.done()
    release.set()
    pending.result()


def test_translate(connect: Connect) -> None:
    class Translator(blitz.Plugin):
        name = "translator"
        translates = ((STRUCT, blitz.type_url(pb.StopRequest)), (STRUCT, blitz.LOGS))

        def translate(self, batch: blitz.Batch) -> Iterator[blitz.Record]:
            assert batch.from_type_url == STRUCT
            for item in batch:
                if text(item) == "fail":
                    raise ValueError("no")
                if text(item) == "wrong":
                    yield item
                yield blitz.record(pb.StopRequest())
                yield blitz.record(pb.StopRequest())

    client = connect(Translator())
    client.Initialize(initialize_request())
    pair = pb.Translation(from_type_url=STRUCT, to_type_url=blitz.type_url(pb.StopRequest))
    ask = pb.GenerateRequest(translation=pair)
    assert client.records(ask) == []
    client.Consume(pb.ConsumeRequest(records=[record("a"), record("b")], translation=pair))
    other = pb.Translation(from_type_url=STRUCT, to_type_url=blitz.LOGS)
    assert client.records(pb.GenerateRequest(translation=other)) == []
    assert client.records(ask) == [blitz.record(pb.StopRequest())] * 4
    assert client.records(ask) == []
    for bad in ("fail", "wrong"):
        # Results of an earlier batch may not turn up as those of one that failed.
        client.Consume(pb.ConsumeRequest(records=[record("a")], translation=pair))
        batch = pb.ConsumeRequest(records=[record("a"), record(bad)], translation=pair)
        fails(lambda batch=batch: client.Consume(batch), grpc.StatusCode.INTERNAL, "")  # type: ignore[misc]
        assert client.records(ask) == []
    unknown = pb.Translation(from_type_url=blitz.LOGS, to_type_url=STRUCT)
    fails(
        lambda: client.records(pb.GenerateRequest(translation=unknown)),
        grpc.StatusCode.INVALID_ARGUMENT,
        "no translation",
    )
    batch = pb.ConsumeRequest(records=[record()], translation=unknown)
    fails(lambda: client.Consume(batch), grpc.StatusCode.INVALID_ARGUMENT, "no translation")


class Effector(blitz.Plugin):
    name = "effector"

    def __init__(self) -> None:
        self.calls: list[str] = []
        self.failure: Exception | None = None

    def start(self) -> None:
        self.calls.append("start")
        if self.failure:
            raise self.failure

    def stop(self) -> None:
        self.calls.append("stop")
        if self.failure:
            raise self.failure


def test_start_and_stop(connect: Connect) -> None:
    plugin = Effector()
    client = connect(plugin)
    fails(lambda: client.Start(pb.StartRequest()), grpc.StatusCode.FAILED_PRECONDITION, "not initialized")
    client.Stop(pb.StopRequest())
    client.Initialize(initialize_request())
    client.Stop(pb.StopRequest())
    assert plugin.calls == []
    client.Start(pb.StartRequest())
    fails(lambda: client.Start(pb.StartRequest()), grpc.StatusCode.FAILED_PRECONDITION, "already started")
    client.Stop(pb.StopRequest())
    client.Stop(pb.StopRequest())
    assert plugin.calls == ["start", "stop"]


def test_stop_cleans_up_after_a_failed_start(connect: Connect) -> None:
    plugin = Effector()
    plugin.failure = OSError("address in use")
    client = connect(plugin)
    client.Initialize(initialize_request())
    fails(lambda: client.Start(pb.StartRequest()), grpc.StatusCode.INTERNAL, "OSError: address in use")
    plugin.failure = None
    client.Stop(pb.StopRequest())
    assert plugin.calls == ["start", "stop"]


@pytest.mark.parametrize("failure", [None, OSError("no")])
def test_close_ends_what_blitz_did_not_stop(failure: Exception | None) -> None:
    plugin = Effector()
    service = Service(plugin)
    assert service.close(0)
    assert plugin.calls == []
    service._started = True
    plugin.failure = failure
    assert service.close(0)
    assert plugin.calls == ["stop"]


def test_close_with_calls_that_do_not_end(connect: Connect) -> None:
    for capability, stopped in (("producer", ["stop"]), ("effector", [])):
        plugin = Effector()
        service = Service(plugin)
        service._started = True
        service._gate._busy.add(capability)
        assert not service.close(0)
        assert plugin.calls == stopped


def test_undeclared_capabilities(connect: Connect) -> None:
    client = connect(Effector())
    client.Initialize(initialize_request())
    code = grpc.StatusCode.UNIMPLEMENTED
    fails(lambda: client.records(tick()), code, "producer")
    fails(lambda: client.records(pb.GenerateRequest(translation=pb.Translation())), code, "translator")
    fails(lambda: client.Consume(pb.ConsumeRequest()), code, "output")
    fails(lambda: client.Consume(pb.ConsumeRequest(translation=pb.Translation())), code, "translator")
    fails(lambda: client.Contribute(pb.ContributeRequest()), code, "datagen_provider")
    producer = connect(Producer())
    producer.Initialize(initialize_request())
    fails(lambda: producer.Start(pb.StartRequest()), code, "effector")
    fails(lambda: producer.records(pb.GenerateRequest()), grpc.StatusCode.INVALID_ARGUMENT, "no purpose")


SURFACES = {
    "seed.users": blitz.Mode.OVERRIDE,
    "value.department": blitz.Mode.ADD,
    "naming.hostname": blitz.Mode.OVERRIDE,
    "environment.users": blitz.Mode.ADD,
    "identity.google.protobuf.Struct": blitz.Mode.ADD,
}


class Provider(blitz.Plugin):
    name = "provider"
    contributes = tuple(blitz.Claim(surface, mode) for surface, mode in SURFACES.items())

    def __init__(self, **parts: Any) -> None:
        self.parts = parts
        self.request: blitz.ContributeRequest | None = None

    def contribute(self, request: blitz.ContributeRequest) -> blitz.ContributeResponse:
        self.request = request
        return blitz.contribution(**self.parts)


def ask_for(*surfaces: str, subjects: int = 0) -> pb.ContributeRequest:
    request = pb.ContributeRequest(seed=-9)
    request.now.FromNanoseconds(1_700_000_000_000_000_001)
    request.config.update({"site": "north"})
    request.base.schema_version = 1
    for surface in surfaces:
        request.grants.add(surface=surface, mode=SURFACES[surface])
    for index in range(subjects):
        request.name_subjects.add(surface="naming.hostname", index=index)
    return request


ENVIRONMENT = blitz.environment_pb2.Environment(users=[blitz.environment_pb2.User(username="a")])
COMPLETE: dict[str, Any] = {
    "seeds": {"seed.users": -4},
    "values": {"value.department": ["Radiology", ("Pharmacy", 3), ("Surgery", 0)]},
    "names": ["n-0", ""],
    "environment": ENVIRONMENT,
    "identities": [Struct()],
}


def test_contribute_to_each_family(connect: Connect) -> None:
    plugin = Provider(**COMPLETE)
    got = connect(plugin).Contribute(ask_for(*SURFACES, subjects=2))
    assert (got.seeds[0].surface, got.seeds[0].seed) == ("seed.users", -4)
    assert [(item.value, item.weight) for item in got.values[0].values] == [
        ("Radiology", 1),
        ("Pharmacy", 3),
        ("Surgery", 0),  # The contract counts it as 1.
    ]
    assert list(got.names) == ["n-0", ""]
    assert (got.environment.schema_version, got.environment.users[0].username) == (1, "a")
    assert got.identities[0].type_url == STRUCT

    request = plugin.request
    assert request is not None
    assert (request.grants, request.config, request.seed) == (SURFACES, {"site": "north"}, -9)
    assert (request.now_unix_nano, request.now.year) == (1_700_000_000_000_000_001, 2023)
    assert request.random(3).uint64() == blitz.Random.derive(-9, 3).uint64()
    assert ([subject.index for subject in request.name_subjects], request.base.schema_version) == ([0, 1], 1)
    assert not ENVIRONMENT.schema_version, "the author's message stays as it was"


@pytest.mark.parametrize(
    ("surfaces", "subjects", "parts", "message"),
    [
        (["seed.users"], 0, {}, "give seeds for ['seed.users']"),
        (["value.department"], 0, {}, "give values for ['value.department']"),
        (["seed.users"], 0, {"seeds": {"seed.users": 1, "seed.dns": 1}}, "seeds"),
        (["naming.hostname"], 2, {"names": ["a"]}, "2 names, but it gave 1"),
        (["environment.users"], 2, {"names": ["a", "b"]}, "0 names, but it gave 2"),
        (["identity.google.protobuf.Struct"], 0, {"environment": ENVIRONMENT}, "gave environment ['users']"),
        (["environment.users"], 0, {"identities": [Struct()]}, "gave identity ['google.protobuf.Struct']"),
        (["value.department"], 0, {"values": {"value.department": [("a", -1)]}}, "weight of 'a'"),
    ],
)
def test_wrong_contributions(
    connect: Connect, surfaces: list[str], subjects: int, parts: dict[str, Any], message: str
) -> None:
    client = connect(Provider(**parts))
    fails(lambda: client.Contribute(ask_for(*surfaces, subjects=subjects)), grpc.StatusCode.INTERNAL, message)


def test_wrong_requests_to_contribute(connect: Connect) -> None:
    client = connect(Provider())
    request = ask_for()
    request.grants.add(surface="environment.users", mode=pb.CONTRIBUTION_MODE_OVERRIDE)
    fails(lambda: client.Contribute(request), grpc.StatusCode.INVALID_ARGUMENT, "no such claim")
    request = ask_for("environment.users", "seed.users", "environment.users")
    fails(
        lambda: client.Contribute(request),
        grpc.StatusCode.INVALID_ARGUMENT,
        "'environment.users' is granted twice",
    )
    request = ask_for("environment.users")
    request.base.schema_version = 9
    fails(lambda: client.Contribute(request), grpc.StatusCode.FAILED_PRECONDITION, "schema version 9")
    request.ClearField("base")
    client.Contribute(request)


def test_methods_that_are_not_overridden() -> None:
    plugin: Any = blitz.Plugin()
    for method, arguments in {
        "produce": 1,
        "deliver": 1,
        "translate": 1,
        "contribute": 1,
        "start": 0,
        "stop": 0,
    }.items():
        with pytest.raises(NotImplementedError):
            getattr(plugin, method)(*[None] * arguments)
