"""The gRPC service in front of a Plugin."""

import logging
import threading
from collections.abc import Generator, Iterable, Iterator
from contextlib import closing, contextmanager
from typing import Any

import grpc

from blitz_plugin._describe import describe
from blitz_plugin._errors import PluginError
from blitz_plugin._plugin import (
    SCHEMA_VERSION,
    Batch,
    ContributeRequest,
    Plugin,
    Snapshot,
    State,
    Tick,
    plain_config,
)
from blitz_plugin._records import TYPE_URL_PREFIX
from blitz_plugin.proto.blitz.environment.v1.environment_pb2 import Environment
from blitz_plugin.proto.blitz.plugin.v1 import plugin_pb2 as pb
from blitz_plugin.proto.blitz.plugin.v1.plugin_pb2_grpc import PluginServiceServicer

_logger = logging.getLogger("blitz_plugin")

# Messages with records stay below this size. The host reads more, but the
# contract asks for it.
MAX_RECORDS_SIZE = 4 << 20
# What a record takes in a message besides its own bytes: a tag and a length.
_FRAMING = 5


class _CallEndedError(Exception):
    """Blitz has given up on a call."""


class _Gate:
    """Lets in one call per capability at a time, and some calls only alone.

    The host keeps to that too. But a call it has given up on may still be
    running here when the next one arrives, so the next one waits.
    """

    def __init__(self) -> None:
        self._changed = threading.Condition()
        self._busy: set[str] = set()
        self._alone = False

    @contextmanager
    def enter(self, capability: str | None, context: Any) -> Iterator[None]:
        """Hold the place of a capability, or all places if it is None."""
        context.add_callback(self._wake)
        with self._changed:
            # Look at the call last, so that none runs that Blitz has counted as failed.
            while self._alone or (capability in self._busy if capability else self._busy):
                if not context.is_active():
                    break
                self._changed.wait()
            if not context.is_active():
                raise _CallEndedError
            if capability:
                self._busy.add(capability)
            else:
                self._alone = True
        try:
            yield
        finally:
            with self._changed:
                if capability:
                    self._busy.discard(capability)
                else:
                    self._alone = False
                self._changed.notify_all()

    def _wake(self) -> None:
        with self._changed:
            self._changed.notify_all()

    def is_free(self, capability: str) -> bool:
        """Report whether no call for a capability is running."""
        with self._changed:
            return capability not in self._busy

    def wait_idle(self, timeout: float) -> bool:
        """Wait until no call is running, and report whether that is so."""
        with self._changed:
            return self._changed.wait_for(lambda: not self._busy and not self._alone, timeout)


class Service(PluginServiceServicer):
    """Serves blitz.plugin.v1 for one plugin."""

    def __init__(self, plugin: Plugin) -> None:
        """Check what the plugin declares."""
        self._plugin = plugin
        self._description = describe(plugin)
        self._gate = _Gate()
        # The rest is only used by a call that the gate let in.
        self._translated: dict[tuple[str, str], list[pb.Record]] = {}
        self._started = False

    def Describe(self, request: pb.DescribeRequest, context: Any) -> pb.DescribeResponse:
        """Report what the plugin is and can do."""
        return self._description

    def Contribute(self, request: pb.ContributeRequest, context: Any) -> pb.ContributeResponse:
        """Return the plugin's part of the environment."""
        with self._call(context, "datagen_provider", alone=True, initialized=False):
            claims = {(claim.surface, claim.mode) for claim in self._description.datagen_provider.claims}
            granted = set()
            for grant in request.grants:
                if (grant.surface, grant.mode) not in claims:
                    raise _invalid(f"the plugin has no such claim on {grant.surface!r}")
                if grant.surface in granted:
                    raise _invalid(f"{grant.surface!r} is granted twice")
                granted.add(grant.surface)
            if request.HasField("base"):
                _check_schema(request.base)
            response = self._plugin.contribute(ContributeRequest(request))
            _check_contribution(request, response)
            return response

    def Initialize(self, request: pb.InitializeRequest, context: Any) -> pb.InitializeResponse:
        """Hand the configuration, seed and first environment to the plugin."""
        with self._call(context, alone=True, initialized=False):
            if self._plugin._state is not None:
                raise _precondition("the plugin is already initialized")
            _check_schema(request.environment_context.environment)
            self._plugin._state = State(
                config=plain_config(request.config),
                seed=request.seed,
                snapshot=Snapshot(request.environment_context),
            )
            try:
                self._plugin.initialize()
            except BaseException:
                self._plugin._state = None
                raise
            return pb.InitializeResponse()

    def OnEnvironmentChange(
        self, request: pb.OnEnvironmentChangeRequest, context: Any
    ) -> pb.OnEnvironmentChangeResponse:
        """Replace the environment."""
        with self._call(context, alone=True):
            _check_schema(request.environment_context.environment)
            self._plugin._told().snapshot = Snapshot(request.environment_context)
            self._plugin.environment_changed()
            return pb.OnEnvironmentChangeResponse()

    def Generate(self, request: pb.GenerateRequest, context: Any) -> Iterator[pb.GenerateResponse]:
        """Send the records of a tick, or the results of a translation."""
        if request.WhichOneof("purpose") == "translation":
            with self._call(context, "translator"):
                pair = self._pair(request.translation)
                yield from _in_messages(self._translated.pop(pair, []), context)
            return
        with self._call(context, "producer"):
            if not request.HasField("tick"):
                raise _invalid("the request has no purpose that this version of the interface knows")
            tick = Tick(request.tick, self._plugin.seed, context.is_active)
            records = _checked(self._plugin.produce(tick), "produce", self._description.producer.type_urls)
            with closing(records):
                yield from _in_messages(records, context)

    def Consume(self, request: pb.ConsumeRequest, context: Any) -> pb.ConsumeResponse:
        """Deliver a batch, or translate it and keep the results for Generate."""
        batch = Batch(request, context.is_active)
        if request.HasField("translation"):
            with self._call(context, "translator"):
                pair = self._pair(request.translation)
                self._translated.pop(pair, None)
                self._translated[pair] = list(_checked(self._plugin.translate(batch), "translate", pair[1:]))
        else:
            with self._call(context, "output"):
                self._plugin.deliver(batch)
        response = pb.ConsumeResponse()
        for index, reason in sorted(batch.rejected.items()):
            response.rejected.add(index=index, reason=reason)
        return response

    def Start(self, request: pb.StartRequest, context: Any) -> pb.StartResponse:
        """Begin the plugin's side effects."""
        with self._call(context, "effector"):
            if self._started:
                raise _precondition("the plugin is already started")
            self._started = True  # Even if it fails, because it may have done half of it.
            self._plugin.start()
            return pb.StartResponse()

    def Stop(self, request: pb.StopRequest, context: Any) -> pb.StopResponse:
        """End the plugin's side effects."""
        with self._call(context, "effector", initialized=False):
            self._stop()
            return pb.StopResponse()

    def close(self, timeout: float) -> bool:
        """End side effects that Blitz did not stop. Report whether all calls have ended.

        Nothing may arrive anymore when this is called.
        """
        idle = self._gate.wait_idle(timeout)
        if self._gate.is_free("effector"):
            try:
                self._stop()
            except BaseException:
                _logger.exception("stop() failed")
        return idle

    def _stop(self) -> None:
        if self._started:
            self._plugin.stop()
            self._started = False

    def _pair(self, translation: pb.Translation) -> tuple[str, str]:
        if translation not in self._description.translator.translations:
            raise _invalid(
                f"no translation from {translation.from_type_url!r} to {translation.to_type_url!r}"
            )
        return translation.from_type_url, translation.to_type_url

    @contextmanager
    def _call(
        self, context: Any, capability: str = "", *, alone: bool = False, initialized: bool = True
    ) -> Iterator[None]:
        """Run a call in its turn, and turn an exception into a gRPC status."""
        if capability and not self._description.HasField(capability):
            context.abort(grpc.StatusCode.UNIMPLEMENTED, f"the plugin does not declare {capability}")
        try:
            with self._gate.enter(None if alone else capability, context):
                if initialized and self._plugin._state is None:
                    raise _precondition("the plugin is not initialized")
                yield
        except GeneratorExit:
            raise  # Blitz has closed the stream.
        except _CallEndedError:
            failure = grpc.StatusCode.CANCELLED, ""  # Nobody reads it.
        except PluginError as error:
            failure = error.code, str(error)
        except BaseException as error:  # Also SystemExit, which would leave the call without an answer.
            _logger.exception("the plugin failed")
            failure = grpc.StatusCode.INTERNAL, f"{type(error).__name__}: {error}"
        else:
            return
        # A text that is not valid Unicode would leave the call without an answer.
        code, message = failure
        context.abort(code, message.encode(errors="backslashreplace").decode())


def _invalid(message: str) -> PluginError:
    return PluginError(message, grpc.StatusCode.INVALID_ARGUMENT)


def _precondition(message: str) -> PluginError:
    return PluginError(message, grpc.StatusCode.FAILED_PRECONDITION)


def _check_schema(environment: Environment) -> None:
    if environment.schema_version != SCHEMA_VERSION:
        raise _precondition(
            f"the environment has schema version {environment.schema_version}, "
            f"but this plugin reads only version {SCHEMA_VERSION}"
        )


def _checked(records: Iterable[pb.Record], method: str, type_urls: Iterable[str]) -> Generator[pb.Record]:
    if records is None:
        raise TypeError(f"{method}() returned None. It has to return or yield records")
    allowed = set(type_urls)
    try:
        for record in records:
            if not isinstance(record, pb.Record):
                raise TypeError(
                    f"{method}() gave a {type(record).__name__}. record() makes a record of a message"
                )
            if record.payload.type_url not in allowed:
                raise ValueError(f"{method}() gave a record of undeclared type {record.payload.type_url!r}")
            yield record
    finally:
        # Run the plugin's own cleanup now, before its next call, and not when the
        # garbage collector gets to it.
        if isinstance(records, Generator):
            records.close()


def _in_messages(records: Iterable[pb.Record], context: Any) -> Iterator[pb.GenerateResponse]:
    """Group records into messages. Those before an error are sent, because they count."""
    message = pb.GenerateResponse()
    size = 0
    failure: BaseException | None = None
    try:
        for record in records:
            if not context.is_active():
                raise _CallEndedError
            added = record.ByteSize() + _FRAMING
            if added >= MAX_RECORDS_SIZE:
                raise ValueError(f"a record of {added} bytes is too large: a message has to be below 4 MiB")
            if size + added >= MAX_RECORDS_SIZE:
                yield message
                message, size = pb.GenerateResponse(), 0
            message.records.append(record)
            size += added
    except GeneratorExit:
        raise
    except BaseException as error:
        failure = error
    if size:
        yield message
    if failure is not None:
        raise failure


def _check_contribution(request: pb.ContributeRequest, response: pb.ContributeResponse) -> None:
    """Raise ValueError unless the response has what was granted and nothing else."""
    granted: dict[str, set[str]] = {}
    for grant in request.grants:
        family, _, member = grant.surface.partition(".")
        granted.setdefault(family, set()).add(member)

    def surfaces(family: str) -> list[str]:
        return sorted(f"{family}.{member}" for member in granted.get(family, ()))

    def check(what: str, got: list[str], want: list[str]) -> None:
        if got != want:
            raise ValueError(f"contribute() has to give {what} for {want}, but it gave them for {got}")

    check("seeds", sorted(entry.surface for entry in response.seeds), surfaces("seed"))
    check("values", sorted(entry.surface for entry in response.values), surfaces("value"))
    names = len(request.name_subjects) if "naming" in granted else 0
    if len(response.names) != names:
        raise ValueError(f"contribute() has to give {names} names, but it gave {len(response.names)}")
    fields = {field.name for field, _ in response.environment.ListFields()} - {"schema_version"}
    types = {identity.type_url.removeprefix(TYPE_URL_PREFIX) for identity in response.identities}
    for family, given in (("environment", fields), ("identity", types)):
        if extra := sorted(given - granted.get(family, set())):
            raise ValueError(f"contribute() gave {family} {extra}, which Blitz did not grant")
