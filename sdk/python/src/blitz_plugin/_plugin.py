"""The class that a plugin author extends, and what its methods receive."""

import dataclasses
import enum
import operator
from collections.abc import Callable, Iterable, Iterator, Mapping, Sequence
from datetime import UTC, datetime
from functools import cached_property
from typing import Any, Self, TypeVar

from google.protobuf.message import Message
from google.protobuf.struct_pb2 import Struct, Value
from google.protobuf.timestamp_pb2 import Timestamp

from blitz_plugin._random import Random
from blitz_plugin._records import type_url
from blitz_plugin.proto.blitz.environment.v1.environment_pb2 import Environment
from blitz_plugin.proto.blitz.plugin.v1 import plugin_pb2 as pb

SCHEMA_VERSION = 1  # of blitz.environment.v1.Environment

_M = TypeVar("_M", bound=Message)


class Mode(enum.IntEnum):
    """How a contribution relates to what Blitz has built in."""

    ADD = pb.CONTRIBUTION_MODE_ADD
    OVERRIDE = pb.CONTRIBUTION_MODE_OVERRIDE


@dataclasses.dataclass(frozen=True)
class Claim:
    """A surface that a plugin can contribute to, such as "naming.hostname"."""

    surface: str
    mode: Mode

    @classmethod
    def add(cls, surface: str) -> Self:
        """Claim to add entries next to the built-in ones."""
        return cls(surface, Mode.ADD)

    @classmethod
    def override(cls, surface: str) -> Self:
        """Claim to replace what is built in, if the user's configuration allows it."""
        return cls(surface, Mode.OVERRIDE)


class _Call:
    def __init__(self, active: Callable[[], bool]) -> None:
        self._active = active

    @property
    def cancelled(self) -> bool:
        """Whether Blitz has given up on this call, so that work on it can end."""
        return not self._active()


class Tick(_Call):
    """One step of a Producer's schedule."""

    def __init__(self, tick: pb.Tick, seed: int, active: Callable[[], bool]) -> None:
        """Wrap the message."""
        super().__init__(active)
        self.index = tick.index
        """Number of the tick, from 0."""
        self.time_unix_nano = tick.time.ToNanoseconds()
        """The simulated time, for the timestamps of records."""
        self._seed = seed

    @cached_property
    def random(self) -> Random:
        """The random numbers of this tick. They follow from the seed and the index."""
        return Random.derive(self._seed, self.index)

    @property
    def time(self) -> datetime:
        """The simulated time, in microseconds because datetime has no more."""
        return _datetime(self.time_unix_nano)


class Batch(_Call):
    """Records to deliver or to translate. Iterate over it to get them."""

    def __init__(self, request: pb.ConsumeRequest, active: Callable[[], bool]) -> None:
        """Wrap the message."""
        super().__init__(active)
        self.records: Sequence[pb.Record] = request.records
        self.from_type_url = request.translation.from_type_url
        """The type of the records to translate."""
        self.to_type_url = request.translation.to_type_url
        """The type to translate them to."""
        self.rejected: dict[int, str] = {}

    def __iter__(self) -> Iterator[pb.Record]:
        """Iterate over the records."""
        return iter(self.records)

    def __len__(self) -> int:
        """Return the number of records."""
        return len(self.records)

    def reject(self, index: int, reason: str) -> None:
        """Give up on the record at a position, from 0, that can never succeed."""
        index = operator.index(index)
        if not 0 <= index < len(self.records):
            raise IndexError(f"the batch has {len(self.records)} records and none at {index}")
        # The reason may quote anything, and must not fail the answer: the batch is delivered.
        self.rejected[index] = str(reason).encode(errors="backslashreplace").decode()


class Snapshot:
    """The simulated environment and the Blitz instances that share it."""

    def __init__(self, context: pb.EnvironmentContext) -> None:
        """Wrap the message."""
        self._context = context

    @property
    def environment(self) -> Environment:
        """The users, machines and everything else. Do not change it."""
        return self._context.environment

    @property
    def revision(self) -> int:
        """Starts at 1 and grows with every change."""
        return self._context.revision

    @property
    def instance(self) -> str:
        """Name of the Blitz instance that runs this plugin, if several share the environment."""
        return self._context.instance

    @property
    def peers(self) -> tuple[str, ...]:
        """Names of the other instances that run now and use the same environment.

        The machines that belong to each instance do not depend on that: they are in
        the partitions of the environment.
        """
        return tuple(self._context.peer_instances)

    def identities(self, message: type[_M]) -> list[_M]:
        """Return the identities of one type that DatagenProvider plugins contributed."""
        found = []
        for identity in self._context.extra_identities:
            opened = message()
            if identity.type_url == type_url(message) and identity.Unpack(opened):
                found.append(opened)
        return found


class ContributeRequest:
    """What a contribution is made from. The same request has to give the same answer."""

    def __init__(self, request: pb.ContributeRequest) -> None:
        """Wrap the message."""
        self.grants = {grant.surface: Mode(grant.mode) for grant in request.grants}
        """The surfaces to contribute to, each with its mode."""
        self.seed = request.seed
        self.now_unix_nano = request.now.ToNanoseconds()
        """The time to use as the current one."""
        self.config = plain_config(request.config)
        """The plugin's configuration. Plugin.config is not set yet."""
        self.base = request.base
        """What has been built so far, for environment and identity surfaces."""
        self.name_subjects: Sequence[pb.NameSubject] = request.name_subjects
        """What needs a name, for naming surfaces."""

    @property
    def now(self) -> datetime:
        """The time to use as the current one, in microseconds."""
        return _datetime(self.now_unix_nano)

    def random(self, *numbers: int) -> Random:
        """Return the random numbers for one purpose, such as a subject's index.

        They are the same whenever it is called, as Blitz expects of every answer.
        """
        return Random.derive(self.seed, *numbers)


def contribution(
    *,
    seeds: Mapping[str, int] | None = None,
    values: Mapping[str, Iterable[str | tuple[str, int]]] | None = None,
    names: Iterable[str] = (),
    environment: Environment | None = None,
    identities: Iterable[Message] = (),
) -> pb.ContributeResponse:
    """Return the answer to a ContributeRequest.

    seeds and values have the granted surfaces as keys. A value is text, or text
    and its weight, where 0 counts as 1. names has one name for each subject, in
    order. environment has only the granted fields, each with at least one entry.
    Every plugin can read identities, so they are no place for secrets.
    """
    response = pb.ContributeResponse(names=names)
    for surface, seed in (seeds or {}).items():
        response.seeds.add(surface=surface, seed=seed)
    for surface, options in (values or {}).items():
        entry = response.values.add(surface=surface)
        for option in options:
            value, weight = (option, 1) if isinstance(option, str) else option
            if weight < 0:
                raise ValueError(f"the weight of {value!r} has to be 0 or more")
            entry.values.add(value=value, weight=weight)
    if environment is not None:
        response.environment.CopyFrom(environment)
        response.environment.schema_version = SCHEMA_VERSION
    for identity in identities:
        # Blitz compares the bytes of two answers, so the order of a map must not matter.
        response.identities.add().Pack(identity, deterministic=True)
    return response


@dataclasses.dataclass
class State:
    """What Blitz has told the plugin."""

    config: dict[str, Any]
    seed: int
    snapshot: Snapshot


class Plugin:
    """A plugin. Extend it, override the methods of the capabilities it has, and serve it.

    Overriding a method declares its capability. Blitz makes one call per
    capability at a time, but calls for different capabilities do overlap, so
    protect what they share.
    """

    name = ""
    """Lowercase letters, digits and hyphens. Error messages use it."""
    version = ""
    """The plugin's own version."""

    produces: Sequence[str] = ()
    """The type URLs that produce gives, such as LOGS."""
    delivers: Sequence[str] = ()
    """The type URLs that deliver takes."""
    translates: Sequence[tuple[str, str]] = ()
    """Pairs of type URLs, from and to, that translate handles."""
    contributes: Sequence[Claim] = ()
    """The surfaces that contribute can fill."""

    _state: State | None = None

    def _told(self) -> State:
        if self._state is None:
            raise RuntimeError("config, seed and environment are not known before initialize")
        return self._state

    @property
    def config(self) -> dict[str, Any]:
        """The plugin's own section of the Blitz configuration."""
        return self._told().config

    @property
    def seed(self) -> int:
        """The seed for every random choice. Tick.random already uses it."""
        return self._told().seed

    @property
    def snapshot(self) -> Snapshot:
        """The latest environment, with its revision, peers and extra identities."""
        return self._told().snapshot

    @property
    def environment(self) -> Environment:
        """The latest simulated environment. Do not change it."""
        return self.snapshot.environment

    def initialize(self) -> None:
        """Check config and get ready. Raise ConfigError if the user has to change something."""

    def environment_changed(self) -> None:
        """Update what was made from the environment. No other call is running.

        Blitz calls it when another instance joins or leaves. If it fails, Blitz can
        call it again with the same revision, so make it safe to repeat. Make it quick
        too, because the plugin does nothing else meanwhile.
        """

    def produce(self, tick: Tick) -> Iterable[pb.Record]:
        """Producer: return or yield the records of a tick."""
        raise NotImplementedError

    def deliver(self, batch: Batch) -> None:
        """Output: deliver a batch and return once the records have arrived."""
        raise NotImplementedError

    def translate(self, batch: Batch) -> Iterable[pb.Record]:
        """Translator: return or yield all results for a batch."""
        raise NotImplementedError

    def start(self) -> None:
        """Effector: begin the side effects and return once they are running."""
        raise NotImplementedError

    def stop(self) -> None:
        """Effector: end the side effects. It also runs after start has failed."""
        raise NotImplementedError

    def contribute(self, request: ContributeRequest) -> pb.ContributeResponse:
        """DatagenProvider: return a contribution for every granted surface."""
        raise NotImplementedError


def plain_config(config: Struct) -> dict[str, Any]:
    """Return a configuration as Python values. A whole number becomes an int."""
    return {key: _plain(value) for key, value in config.fields.items()}


def _plain(value: Value) -> Any:
    match value.WhichOneof("kind"):
        case "struct_value":
            return plain_config(value.struct_value)
        case "list_value":
            return [_plain(item) for item in value.list_value.values]
        case "number_value":
            number = value.number_value
            # Beyond 2**53 a double may have been rounded, so it stays one.
            return int(number) if number.is_integer() and abs(number) <= 1 << 53 else number
        case "string_value":
            return value.string_value
        case "bool_value":
            return value.bool_value
    return None


def _datetime(unix_nano: int) -> datetime:
    timestamp = Timestamp()
    timestamp.FromNanoseconds(unix_nano)
    return timestamp.ToDatetime(tzinfo=UTC)
