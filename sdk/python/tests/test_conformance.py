"""Runs the example plugin of every SDK, and expects the same of all of them.

It is a Python test because only the Python tests have Go and Python in CI.
"""

from collections.abc import Callable, Iterator
from pathlib import Path
from typing import Any

import grpc
import pytest
from conftest import Client, Hosted, environment_context, tick
from opentelemetry.proto.logs.v1.logs_pb2 import LogRecord, ResourceLogs

import blitz_plugin as blitz
from blitz_plugin import environment_pb2
from blitz_plugin import plugin_pb2 as pb

SDK = Path(__file__).parents[2]
Plugins = dict[str, Client]

SEEDS = [0, 1, 42, -1, 2**53 + 1, 2**63 - 1, -(2**63)]
INDEXES = [*range(20), 2**32, 2**53 + 1, 2**63, 2**64 - 1]
MOMENTS = [0, 999_999_999, 1_709_251_199_999_999_999, 2**63 - 1]
UNICODE = ["Zoë", "山田太郎", "👩‍⚕️", "e\u0301", "\u202eabc", 'a b=c%s%d{0}\n\t"\\', "\x00", "\U0010ffff"]


@pytest.fixture
def start(build: Callable[[str], Path], host: Callable[..., Hosted]) -> Iterator[Callable[[], Plugins]]:
    """Starts the three plugins, and expects them to end well."""
    started: list[Hosted] = []

    def run() -> Plugins:
        go = build("../../../go/examples/doorbadges")
        lua = build("../../../lua/cmd/blitz-lua")
        hosts = {
            "go": host(go, interpreter=()),
            "python": host(SDK / "python/examples/door_badges.py"),
            "lua": host(lua, SDK / "lua/examples/door-badges.lua", interpreter=()),
        }
        started.extend(hosts.values())
        return {language: hosted.connect() for language, hosted in hosts.items()}

    yield run
    assert [hosted.stop()["exit_code"] for hosted in started] == [0] * len(started)


def same(plugins: Plugins, call: Callable[[Client], Any]) -> Any:
    """What a call gives, which has to be the same in every language."""
    results = {language: call(client) for language, client in plugins.items()}
    for language, result in results.items():
        assert result == results["go"], f"{language} differs from go"
    return results["go"]


def generate(plugins: Plugins, index: int, time: int = 1_700_000_000_123_456_789) -> LogRecord:
    """The log record of a tick. All that surrounds it is compared too."""
    request = pb.GenerateRequest()
    request.tick.index = index
    request.tick.time.FromNanoseconds(time)
    (logs,) = same(
        plugins,
        lambda client: [blitz.unpack(record, ResourceLogs) for record in client.records(request)],
    )
    ((log,),) = [scope.log_records for scope in logs.scope_logs]
    assert isinstance(log, LogRecord)
    return log


def bodies(plugins: Plugins, indexes: list[int]) -> list[str]:
    return [generate(plugins, index).body.string_value for index in indexes]


def refusal(call: Callable[[], Any]) -> grpc.StatusCode:
    with pytest.raises(grpc.RpcError) as caught:
        call()
    code: grpc.StatusCode = caught.value.code()
    return code


def initialize(
    plugins: Plugins, seed: int = 7, config: dict[str, Any] | None = None, context: Any = None
) -> None:
    request = pb.InitializeRequest(environment_context=context or environment_context(), seed=seed)
    request.config.update(config or {})
    same(plugins, lambda client: client.Initialize(request))


def test_describe(start: Callable[[], Plugins]) -> None:
    description = same(start(), lambda client: client.Describe(pb.DescribeRequest()))
    assert (description.name, description.version) == ("door-badges", "1.0.0")
    assert [field.name for field, _ in description.ListFields()] == [
        "interface_versions",
        "name",
        "version",
        "producer",
    ]


@pytest.mark.parametrize("seed", SEEDS)
def test_seeds(start: Callable[[], Plugins], seed: int) -> None:
    plugins = start()
    initialize(plugins, seed, {"doors": ["lobby", "pharmacy", "roof"]})
    lines = bodies(plugins, INDEXES)
    assert len(set(lines)) > 5
    assert bodies(plugins, INDEXES[:3]) == lines[:3]


def test_seeds_differ(start: Callable[[], Plugins]) -> None:
    runs = []
    for seed in (2**53, 2**53 + 1):
        plugins = start()
        initialize(plugins, seed)
        runs.append(bodies(plugins, INDEXES))
    assert runs[0] != runs[1]


def test_times(start: Callable[[], Plugins]) -> None:
    plugins = start()
    initialize(plugins)
    for moment in MOMENTS:
        assert generate(plugins, 0, moment).time_unix_nano == moment


@pytest.mark.parametrize(
    ("config", "doors"),
    [
        ({}, {"lobby"}),
        ({"doors": None}, {"lobby"}),
        ({"doors": ["pharmacy"]}, {"pharmacy"}),
        ({"doors": ["a", "a", "b"]}, {"a", "b"}),
        ({"doors": UNICODE}, set(UNICODE)),
    ],
)
def test_configurations(start: Callable[[], Plugins], config: dict[str, Any], doors: set[str]) -> None:
    plugins = start()
    initialize(plugins, config=config)
    lines = bodies(plugins, list(range(60)))
    assert {line.split(" door=", 1)[1] for line in lines} == doors


@pytest.mark.parametrize(
    "config",
    [
        {"doors": []},
        {"doors": "lobby"},
        {"doors": 1},
        {"doors": False},
        {"doors": {}},
        {"doors": {"a": "lobby"}},
        {"doors": ["lobby", 2**53]},
        {"doors": ["lobby", True]},
        {"doors": [["lobby"]]},
        {"doors": ["lobby", None]},
        {"doors": ["lobby", ""]},
        {"door": ["lobby"]},
        {"doors": ["lobby"], "rate": 1},
    ],
    ids=str,
)
def test_wrong_configurations(start: Callable[[], Plugins], config: dict[str, Any]) -> None:
    request = pb.InitializeRequest(environment_context=environment_context(), seed=7)
    request.config.update(config)
    plugins = start()
    code = same(plugins, lambda client: refusal(lambda: client.Initialize(request)))
    assert code == grpc.StatusCode.INVALID_ARGUMENT
    initialize(plugins)
    assert "door=lobby" in generate(plugins, 0).body.string_value


def test_environments(start: Callable[[], Plugins]) -> None:
    plugins = start()
    initialize(plugins, context=people(1, *UNICODE))
    lines = bodies(plugins, list(range(60)))
    assert {line.split(" user=", 1)[1].rsplit(" door=", 1)[0] for line in lines} == set(UNICODE)

    change = pb.OnEnvironmentChangeRequest(environment_context=people(2, "newcomer"))
    same(plugins, lambda client: client.OnEnvironmentChange(change))
    assert all("user=newcomer" in line for line in bodies(plugins, [0, 1]))

    empty = pb.OnEnvironmentChangeRequest(environment_context=people(3))
    same(plugins, lambda client: client.OnEnvironmentChange(empty))
    same(plugins, lambda client: refusal(lambda: client.records(tick())))


def people(revision: int, *names: str) -> pb.EnvironmentContext:
    users = [environment_pb2.User(username=name) for name in names]
    environment = environment_pb2.Environment(schema_version=1, users=users)
    return pb.EnvironmentContext(environment=environment, revision=revision)
