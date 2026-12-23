import datetime

from blitz_plugin.proto.blitz.environment.v1 import environment_pb2 as _environment_pb2
from google.protobuf import any_pb2 as _any_pb2
from google.protobuf import struct_pb2 as _struct_pb2
from google.protobuf import timestamp_pb2 as _timestamp_pb2
from google.protobuf.internal import containers as _containers
from google.protobuf.internal import enum_type_wrapper as _enum_type_wrapper
from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from collections.abc import Iterable as _Iterable, Mapping as _Mapping
from typing import ClassVar as _ClassVar, Optional as _Optional, Union as _Union

DESCRIPTOR: _descriptor.FileDescriptor

class ContributionMode(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    CONTRIBUTION_MODE_UNSPECIFIED: _ClassVar[ContributionMode]
    CONTRIBUTION_MODE_ADD: _ClassVar[ContributionMode]
    CONTRIBUTION_MODE_OVERRIDE: _ClassVar[ContributionMode]
CONTRIBUTION_MODE_UNSPECIFIED: ContributionMode
CONTRIBUTION_MODE_ADD: ContributionMode
CONTRIBUTION_MODE_OVERRIDE: ContributionMode

class Record(_message.Message):
    __slots__ = ("payload",)
    PAYLOAD_FIELD_NUMBER: _ClassVar[int]
    payload: _any_pb2.Any
    def __init__(self, payload: _Optional[_Union[_any_pb2.Any, _Mapping]] = ...) -> None: ...

class EnvironmentContext(_message.Message):
    __slots__ = ("environment", "revision", "extra_identities", "instance", "peer_instances")
    ENVIRONMENT_FIELD_NUMBER: _ClassVar[int]
    REVISION_FIELD_NUMBER: _ClassVar[int]
    EXTRA_IDENTITIES_FIELD_NUMBER: _ClassVar[int]
    INSTANCE_FIELD_NUMBER: _ClassVar[int]
    PEER_INSTANCES_FIELD_NUMBER: _ClassVar[int]
    environment: _environment_pb2.Environment
    revision: int
    extra_identities: _containers.RepeatedCompositeFieldContainer[_any_pb2.Any]
    instance: str
    peer_instances: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, environment: _Optional[_Union[_environment_pb2.Environment, _Mapping]] = ..., revision: _Optional[int] = ..., extra_identities: _Optional[_Iterable[_Union[_any_pb2.Any, _Mapping]]] = ..., instance: _Optional[str] = ..., peer_instances: _Optional[_Iterable[str]] = ...) -> None: ...

class DescribeRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class DescribeResponse(_message.Message):
    __slots__ = ("interface_versions", "name", "version", "producer", "output", "translator", "effector", "datagen_provider")
    INTERFACE_VERSIONS_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    VERSION_FIELD_NUMBER: _ClassVar[int]
    PRODUCER_FIELD_NUMBER: _ClassVar[int]
    OUTPUT_FIELD_NUMBER: _ClassVar[int]
    TRANSLATOR_FIELD_NUMBER: _ClassVar[int]
    EFFECTOR_FIELD_NUMBER: _ClassVar[int]
    DATAGEN_PROVIDER_FIELD_NUMBER: _ClassVar[int]
    interface_versions: _containers.RepeatedScalarFieldContainer[int]
    name: str
    version: str
    producer: ProducerCapability
    output: OutputCapability
    translator: TranslatorCapability
    effector: EffectorCapability
    datagen_provider: DatagenProviderCapability
    def __init__(self, interface_versions: _Optional[_Iterable[int]] = ..., name: _Optional[str] = ..., version: _Optional[str] = ..., producer: _Optional[_Union[ProducerCapability, _Mapping]] = ..., output: _Optional[_Union[OutputCapability, _Mapping]] = ..., translator: _Optional[_Union[TranslatorCapability, _Mapping]] = ..., effector: _Optional[_Union[EffectorCapability, _Mapping]] = ..., datagen_provider: _Optional[_Union[DatagenProviderCapability, _Mapping]] = ...) -> None: ...

class ProducerCapability(_message.Message):
    __slots__ = ("type_urls",)
    TYPE_URLS_FIELD_NUMBER: _ClassVar[int]
    type_urls: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, type_urls: _Optional[_Iterable[str]] = ...) -> None: ...

class OutputCapability(_message.Message):
    __slots__ = ("type_urls",)
    TYPE_URLS_FIELD_NUMBER: _ClassVar[int]
    type_urls: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, type_urls: _Optional[_Iterable[str]] = ...) -> None: ...

class TranslatorCapability(_message.Message):
    __slots__ = ("translations",)
    TRANSLATIONS_FIELD_NUMBER: _ClassVar[int]
    translations: _containers.RepeatedCompositeFieldContainer[Translation]
    def __init__(self, translations: _Optional[_Iterable[_Union[Translation, _Mapping]]] = ...) -> None: ...

class Translation(_message.Message):
    __slots__ = ("from_type_url", "to_type_url")
    FROM_TYPE_URL_FIELD_NUMBER: _ClassVar[int]
    TO_TYPE_URL_FIELD_NUMBER: _ClassVar[int]
    from_type_url: str
    to_type_url: str
    def __init__(self, from_type_url: _Optional[str] = ..., to_type_url: _Optional[str] = ...) -> None: ...

class EffectorCapability(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class DatagenProviderCapability(_message.Message):
    __slots__ = ("claims",)
    CLAIMS_FIELD_NUMBER: _ClassVar[int]
    claims: _containers.RepeatedCompositeFieldContainer[SurfaceClaim]
    def __init__(self, claims: _Optional[_Iterable[_Union[SurfaceClaim, _Mapping]]] = ...) -> None: ...

class SurfaceClaim(_message.Message):
    __slots__ = ("surface", "mode", "priority")
    SURFACE_FIELD_NUMBER: _ClassVar[int]
    MODE_FIELD_NUMBER: _ClassVar[int]
    PRIORITY_FIELD_NUMBER: _ClassVar[int]
    surface: str
    mode: ContributionMode
    priority: int
    def __init__(self, surface: _Optional[str] = ..., mode: _Optional[_Union[ContributionMode, str]] = ..., priority: _Optional[int] = ...) -> None: ...

class ContributeRequest(_message.Message):
    __slots__ = ("grants", "seed", "now", "config", "base", "name_subjects")
    GRANTS_FIELD_NUMBER: _ClassVar[int]
    SEED_FIELD_NUMBER: _ClassVar[int]
    NOW_FIELD_NUMBER: _ClassVar[int]
    CONFIG_FIELD_NUMBER: _ClassVar[int]
    BASE_FIELD_NUMBER: _ClassVar[int]
    NAME_SUBJECTS_FIELD_NUMBER: _ClassVar[int]
    grants: _containers.RepeatedCompositeFieldContainer[SurfaceGrant]
    seed: int
    now: _timestamp_pb2.Timestamp
    config: _struct_pb2.Struct
    base: _environment_pb2.Environment
    name_subjects: _containers.RepeatedCompositeFieldContainer[NameSubject]
    def __init__(self, grants: _Optional[_Iterable[_Union[SurfaceGrant, _Mapping]]] = ..., seed: _Optional[int] = ..., now: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., config: _Optional[_Union[_struct_pb2.Struct, _Mapping]] = ..., base: _Optional[_Union[_environment_pb2.Environment, _Mapping]] = ..., name_subjects: _Optional[_Iterable[_Union[NameSubject, _Mapping]]] = ...) -> None: ...

class SurfaceGrant(_message.Message):
    __slots__ = ("surface", "mode")
    SURFACE_FIELD_NUMBER: _ClassVar[int]
    MODE_FIELD_NUMBER: _ClassVar[int]
    surface: str
    mode: ContributionMode
    def __init__(self, surface: _Optional[str] = ..., mode: _Optional[_Union[ContributionMode, str]] = ...) -> None: ...

class NameSubject(_message.Message):
    __slots__ = ("surface", "index", "default_name", "system", "storage_system", "network_system", "user", "group", "network", "object_store", "backup_appliance", "hci_node", "mainframe", "edge_gateway")
    SURFACE_FIELD_NUMBER: _ClassVar[int]
    INDEX_FIELD_NUMBER: _ClassVar[int]
    DEFAULT_NAME_FIELD_NUMBER: _ClassVar[int]
    SYSTEM_FIELD_NUMBER: _ClassVar[int]
    STORAGE_SYSTEM_FIELD_NUMBER: _ClassVar[int]
    NETWORK_SYSTEM_FIELD_NUMBER: _ClassVar[int]
    USER_FIELD_NUMBER: _ClassVar[int]
    GROUP_FIELD_NUMBER: _ClassVar[int]
    NETWORK_FIELD_NUMBER: _ClassVar[int]
    OBJECT_STORE_FIELD_NUMBER: _ClassVar[int]
    BACKUP_APPLIANCE_FIELD_NUMBER: _ClassVar[int]
    HCI_NODE_FIELD_NUMBER: _ClassVar[int]
    MAINFRAME_FIELD_NUMBER: _ClassVar[int]
    EDGE_GATEWAY_FIELD_NUMBER: _ClassVar[int]
    surface: str
    index: int
    default_name: str
    system: _environment_pb2.System
    storage_system: _environment_pb2.StorageSystem
    network_system: _environment_pb2.NetworkSystem
    user: _environment_pb2.User
    group: _environment_pb2.Group
    network: _environment_pb2.Network
    object_store: _environment_pb2.ObjectStore
    backup_appliance: _environment_pb2.BackupAppliance
    hci_node: _environment_pb2.HciNode
    mainframe: _environment_pb2.Mainframe
    edge_gateway: _environment_pb2.EdgeGateway
    def __init__(self, surface: _Optional[str] = ..., index: _Optional[int] = ..., default_name: _Optional[str] = ..., system: _Optional[_Union[_environment_pb2.System, _Mapping]] = ..., storage_system: _Optional[_Union[_environment_pb2.StorageSystem, _Mapping]] = ..., network_system: _Optional[_Union[_environment_pb2.NetworkSystem, _Mapping]] = ..., user: _Optional[_Union[_environment_pb2.User, _Mapping]] = ..., group: _Optional[_Union[_environment_pb2.Group, _Mapping]] = ..., network: _Optional[_Union[_environment_pb2.Network, _Mapping]] = ..., object_store: _Optional[_Union[_environment_pb2.ObjectStore, _Mapping]] = ..., backup_appliance: _Optional[_Union[_environment_pb2.BackupAppliance, _Mapping]] = ..., hci_node: _Optional[_Union[_environment_pb2.HciNode, _Mapping]] = ..., mainframe: _Optional[_Union[_environment_pb2.Mainframe, _Mapping]] = ..., edge_gateway: _Optional[_Union[_environment_pb2.EdgeGateway, _Mapping]] = ...) -> None: ...

class ContributeResponse(_message.Message):
    __slots__ = ("seeds", "values", "names", "environment", "identities", "profiles")
    SEEDS_FIELD_NUMBER: _ClassVar[int]
    VALUES_FIELD_NUMBER: _ClassVar[int]
    NAMES_FIELD_NUMBER: _ClassVar[int]
    ENVIRONMENT_FIELD_NUMBER: _ClassVar[int]
    IDENTITIES_FIELD_NUMBER: _ClassVar[int]
    PROFILES_FIELD_NUMBER: _ClassVar[int]
    seeds: _containers.RepeatedCompositeFieldContainer[SeedContribution]
    values: _containers.RepeatedCompositeFieldContainer[ValueContribution]
    names: _containers.RepeatedScalarFieldContainer[str]
    environment: _environment_pb2.Environment
    identities: _containers.RepeatedCompositeFieldContainer[_any_pb2.Any]
    profiles: _containers.RepeatedCompositeFieldContainer[ProfileContribution]
    def __init__(self, seeds: _Optional[_Iterable[_Union[SeedContribution, _Mapping]]] = ..., values: _Optional[_Iterable[_Union[ValueContribution, _Mapping]]] = ..., names: _Optional[_Iterable[str]] = ..., environment: _Optional[_Union[_environment_pb2.Environment, _Mapping]] = ..., identities: _Optional[_Iterable[_Union[_any_pb2.Any, _Mapping]]] = ..., profiles: _Optional[_Iterable[_Union[ProfileContribution, _Mapping]]] = ...) -> None: ...

class SeedContribution(_message.Message):
    __slots__ = ("surface", "seed")
    SURFACE_FIELD_NUMBER: _ClassVar[int]
    SEED_FIELD_NUMBER: _ClassVar[int]
    surface: str
    seed: int
    def __init__(self, surface: _Optional[str] = ..., seed: _Optional[int] = ...) -> None: ...

class ValueContribution(_message.Message):
    __slots__ = ("surface", "values")
    SURFACE_FIELD_NUMBER: _ClassVar[int]
    VALUES_FIELD_NUMBER: _ClassVar[int]
    surface: str
    values: _containers.RepeatedCompositeFieldContainer[WeightedValue]
    def __init__(self, surface: _Optional[str] = ..., values: _Optional[_Iterable[_Union[WeightedValue, _Mapping]]] = ...) -> None: ...

class WeightedValue(_message.Message):
    __slots__ = ("value", "weight")
    VALUE_FIELD_NUMBER: _ClassVar[int]
    WEIGHT_FIELD_NUMBER: _ClassVar[int]
    value: str
    weight: int
    def __init__(self, value: _Optional[str] = ..., weight: _Optional[int] = ...) -> None: ...

class ProfileContribution(_message.Message):
    __slots__ = ("surface", "name", "settings")
    SURFACE_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    SETTINGS_FIELD_NUMBER: _ClassVar[int]
    surface: str
    name: str
    settings: _struct_pb2.Struct
    def __init__(self, surface: _Optional[str] = ..., name: _Optional[str] = ..., settings: _Optional[_Union[_struct_pb2.Struct, _Mapping]] = ...) -> None: ...

class InitializeRequest(_message.Message):
    __slots__ = ("environment_context", "config", "seed")
    ENVIRONMENT_CONTEXT_FIELD_NUMBER: _ClassVar[int]
    CONFIG_FIELD_NUMBER: _ClassVar[int]
    SEED_FIELD_NUMBER: _ClassVar[int]
    environment_context: EnvironmentContext
    config: _struct_pb2.Struct
    seed: int
    def __init__(self, environment_context: _Optional[_Union[EnvironmentContext, _Mapping]] = ..., config: _Optional[_Union[_struct_pb2.Struct, _Mapping]] = ..., seed: _Optional[int] = ...) -> None: ...

class InitializeResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class OnEnvironmentChangeRequest(_message.Message):
    __slots__ = ("environment_context",)
    ENVIRONMENT_CONTEXT_FIELD_NUMBER: _ClassVar[int]
    environment_context: EnvironmentContext
    def __init__(self, environment_context: _Optional[_Union[EnvironmentContext, _Mapping]] = ...) -> None: ...

class OnEnvironmentChangeResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class GenerateRequest(_message.Message):
    __slots__ = ("tick", "translation")
    TICK_FIELD_NUMBER: _ClassVar[int]
    TRANSLATION_FIELD_NUMBER: _ClassVar[int]
    tick: Tick
    translation: Translation
    def __init__(self, tick: _Optional[_Union[Tick, _Mapping]] = ..., translation: _Optional[_Union[Translation, _Mapping]] = ...) -> None: ...

class Tick(_message.Message):
    __slots__ = ("index", "time")
    INDEX_FIELD_NUMBER: _ClassVar[int]
    TIME_FIELD_NUMBER: _ClassVar[int]
    index: int
    time: _timestamp_pb2.Timestamp
    def __init__(self, index: _Optional[int] = ..., time: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ...) -> None: ...

class GenerateResponse(_message.Message):
    __slots__ = ("records",)
    RECORDS_FIELD_NUMBER: _ClassVar[int]
    records: _containers.RepeatedCompositeFieldContainer[Record]
    def __init__(self, records: _Optional[_Iterable[_Union[Record, _Mapping]]] = ...) -> None: ...

class ConsumeRequest(_message.Message):
    __slots__ = ("records", "translation")
    RECORDS_FIELD_NUMBER: _ClassVar[int]
    TRANSLATION_FIELD_NUMBER: _ClassVar[int]
    records: _containers.RepeatedCompositeFieldContainer[Record]
    translation: Translation
    def __init__(self, records: _Optional[_Iterable[_Union[Record, _Mapping]]] = ..., translation: _Optional[_Union[Translation, _Mapping]] = ...) -> None: ...

class ConsumeResponse(_message.Message):
    __slots__ = ("rejected",)
    REJECTED_FIELD_NUMBER: _ClassVar[int]
    rejected: _containers.RepeatedCompositeFieldContainer[RejectedRecord]
    def __init__(self, rejected: _Optional[_Iterable[_Union[RejectedRecord, _Mapping]]] = ...) -> None: ...

class RejectedRecord(_message.Message):
    __slots__ = ("index", "reason")
    INDEX_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    index: int
    reason: str
    def __init__(self, index: _Optional[int] = ..., reason: _Optional[str] = ...) -> None: ...

class StartRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class StartResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class StopRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class StopResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...
