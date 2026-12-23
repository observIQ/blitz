import datetime

from google.protobuf import any_pb2 as _any_pb2
from google.protobuf import timestamp_pb2 as _timestamp_pb2
from google.protobuf.internal import containers as _containers
from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from collections.abc import Iterable as _Iterable, Mapping as _Mapping
from typing import ClassVar as _ClassVar, Optional as _Optional, Union as _Union

DESCRIPTOR: _descriptor.FileDescriptor

class Environment(_message.Message):
    __slots__ = ("schema_version", "trace_context", "domain", "networks", "users", "groups", "systems", "storage_systems", "network_systems", "object_stores", "backup_appliances", "hci_nodes", "mainframes", "edge_gateways", "sites", "time_servers", "start", "directory", "service_accounts", "credentials", "certificates", "access_roles", "access_policies", "dns_suffix", "relationships", "change_events", "user_programs", "failures", "partitions", "traffic", "extra_identities")
    SCHEMA_VERSION_FIELD_NUMBER: _ClassVar[int]
    TRACE_CONTEXT_FIELD_NUMBER: _ClassVar[int]
    DOMAIN_FIELD_NUMBER: _ClassVar[int]
    NETWORKS_FIELD_NUMBER: _ClassVar[int]
    USERS_FIELD_NUMBER: _ClassVar[int]
    GROUPS_FIELD_NUMBER: _ClassVar[int]
    SYSTEMS_FIELD_NUMBER: _ClassVar[int]
    STORAGE_SYSTEMS_FIELD_NUMBER: _ClassVar[int]
    NETWORK_SYSTEMS_FIELD_NUMBER: _ClassVar[int]
    OBJECT_STORES_FIELD_NUMBER: _ClassVar[int]
    BACKUP_APPLIANCES_FIELD_NUMBER: _ClassVar[int]
    HCI_NODES_FIELD_NUMBER: _ClassVar[int]
    MAINFRAMES_FIELD_NUMBER: _ClassVar[int]
    EDGE_GATEWAYS_FIELD_NUMBER: _ClassVar[int]
    SITES_FIELD_NUMBER: _ClassVar[int]
    TIME_SERVERS_FIELD_NUMBER: _ClassVar[int]
    START_FIELD_NUMBER: _ClassVar[int]
    DIRECTORY_FIELD_NUMBER: _ClassVar[int]
    SERVICE_ACCOUNTS_FIELD_NUMBER: _ClassVar[int]
    CREDENTIALS_FIELD_NUMBER: _ClassVar[int]
    CERTIFICATES_FIELD_NUMBER: _ClassVar[int]
    ACCESS_ROLES_FIELD_NUMBER: _ClassVar[int]
    ACCESS_POLICIES_FIELD_NUMBER: _ClassVar[int]
    DNS_SUFFIX_FIELD_NUMBER: _ClassVar[int]
    RELATIONSHIPS_FIELD_NUMBER: _ClassVar[int]
    CHANGE_EVENTS_FIELD_NUMBER: _ClassVar[int]
    USER_PROGRAMS_FIELD_NUMBER: _ClassVar[int]
    FAILURES_FIELD_NUMBER: _ClassVar[int]
    PARTITIONS_FIELD_NUMBER: _ClassVar[int]
    TRAFFIC_FIELD_NUMBER: _ClassVar[int]
    EXTRA_IDENTITIES_FIELD_NUMBER: _ClassVar[int]
    schema_version: int
    trace_context: TraceContext
    domain: Domain
    networks: _containers.RepeatedCompositeFieldContainer[Network]
    users: _containers.RepeatedCompositeFieldContainer[User]
    groups: _containers.RepeatedCompositeFieldContainer[Group]
    systems: _containers.RepeatedCompositeFieldContainer[System]
    storage_systems: _containers.RepeatedCompositeFieldContainer[StorageSystem]
    network_systems: _containers.RepeatedCompositeFieldContainer[NetworkSystem]
    object_stores: _containers.RepeatedCompositeFieldContainer[ObjectStore]
    backup_appliances: _containers.RepeatedCompositeFieldContainer[BackupAppliance]
    hci_nodes: _containers.RepeatedCompositeFieldContainer[HciNode]
    mainframes: _containers.RepeatedCompositeFieldContainer[Mainframe]
    edge_gateways: _containers.RepeatedCompositeFieldContainer[EdgeGateway]
    sites: _containers.RepeatedCompositeFieldContainer[Site]
    time_servers: _containers.RepeatedCompositeFieldContainer[TimeServer]
    start: _timestamp_pb2.Timestamp
    directory: Directory
    service_accounts: _containers.RepeatedCompositeFieldContainer[ServiceAccount]
    credentials: _containers.RepeatedCompositeFieldContainer[Credential]
    certificates: _containers.RepeatedCompositeFieldContainer[ServerCertificate]
    access_roles: _containers.RepeatedCompositeFieldContainer[AccessRole]
    access_policies: _containers.RepeatedCompositeFieldContainer[AccessPolicy]
    dns_suffix: str
    relationships: _containers.RepeatedCompositeFieldContainer[Relationship]
    change_events: _containers.RepeatedCompositeFieldContainer[ChangeEvent]
    user_programs: _containers.RepeatedCompositeFieldContainer[UserProgram]
    failures: _containers.RepeatedCompositeFieldContainer[Failure]
    partitions: _containers.RepeatedCompositeFieldContainer[Partition]
    traffic: Traffic
    extra_identities: _containers.RepeatedCompositeFieldContainer[_any_pb2.Any]
    def __init__(self, schema_version: _Optional[int] = ..., trace_context: _Optional[_Union[TraceContext, _Mapping]] = ..., domain: _Optional[_Union[Domain, _Mapping]] = ..., networks: _Optional[_Iterable[_Union[Network, _Mapping]]] = ..., users: _Optional[_Iterable[_Union[User, _Mapping]]] = ..., groups: _Optional[_Iterable[_Union[Group, _Mapping]]] = ..., systems: _Optional[_Iterable[_Union[System, _Mapping]]] = ..., storage_systems: _Optional[_Iterable[_Union[StorageSystem, _Mapping]]] = ..., network_systems: _Optional[_Iterable[_Union[NetworkSystem, _Mapping]]] = ..., object_stores: _Optional[_Iterable[_Union[ObjectStore, _Mapping]]] = ..., backup_appliances: _Optional[_Iterable[_Union[BackupAppliance, _Mapping]]] = ..., hci_nodes: _Optional[_Iterable[_Union[HciNode, _Mapping]]] = ..., mainframes: _Optional[_Iterable[_Union[Mainframe, _Mapping]]] = ..., edge_gateways: _Optional[_Iterable[_Union[EdgeGateway, _Mapping]]] = ..., sites: _Optional[_Iterable[_Union[Site, _Mapping]]] = ..., time_servers: _Optional[_Iterable[_Union[TimeServer, _Mapping]]] = ..., start: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., directory: _Optional[_Union[Directory, _Mapping]] = ..., service_accounts: _Optional[_Iterable[_Union[ServiceAccount, _Mapping]]] = ..., credentials: _Optional[_Iterable[_Union[Credential, _Mapping]]] = ..., certificates: _Optional[_Iterable[_Union[ServerCertificate, _Mapping]]] = ..., access_roles: _Optional[_Iterable[_Union[AccessRole, _Mapping]]] = ..., access_policies: _Optional[_Iterable[_Union[AccessPolicy, _Mapping]]] = ..., dns_suffix: _Optional[str] = ..., relationships: _Optional[_Iterable[_Union[Relationship, _Mapping]]] = ..., change_events: _Optional[_Iterable[_Union[ChangeEvent, _Mapping]]] = ..., user_programs: _Optional[_Iterable[_Union[UserProgram, _Mapping]]] = ..., failures: _Optional[_Iterable[_Union[Failure, _Mapping]]] = ..., partitions: _Optional[_Iterable[_Union[Partition, _Mapping]]] = ..., traffic: _Optional[_Union[Traffic, _Mapping]] = ..., extra_identities: _Optional[_Iterable[_Union[_any_pb2.Any, _Mapping]]] = ...) -> None: ...

class Traffic(_message.Message):
    __slots__ = ("start", "seed")
    START_FIELD_NUMBER: _ClassVar[int]
    SEED_FIELD_NUMBER: _ClassVar[int]
    start: _timestamp_pb2.Timestamp
    seed: int
    def __init__(self, start: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., seed: _Optional[int] = ...) -> None: ...

class UserProgram(_message.Message):
    __slots__ = ("runtime", "name", "version")
    RUNTIME_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    VERSION_FIELD_NUMBER: _ClassVar[int]
    runtime: str
    name: str
    version: str
    def __init__(self, runtime: _Optional[str] = ..., name: _Optional[str] = ..., version: _Optional[str] = ...) -> None: ...

class ChangeEvent(_message.Message):
    __slots__ = ("time", "kind", "target", "subject", "to", "os", "outage", "lasts", "rate", "error_share", "latency", "peers", "peer_rate")
    TIME_FIELD_NUMBER: _ClassVar[int]
    KIND_FIELD_NUMBER: _ClassVar[int]
    TARGET_FIELD_NUMBER: _ClassVar[int]
    SUBJECT_FIELD_NUMBER: _ClassVar[int]
    FROM_FIELD_NUMBER: _ClassVar[int]
    TO_FIELD_NUMBER: _ClassVar[int]
    OS_FIELD_NUMBER: _ClassVar[int]
    OUTAGE_FIELD_NUMBER: _ClassVar[int]
    LASTS_FIELD_NUMBER: _ClassVar[int]
    RATE_FIELD_NUMBER: _ClassVar[int]
    ERROR_SHARE_FIELD_NUMBER: _ClassVar[int]
    LATENCY_FIELD_NUMBER: _ClassVar[int]
    PEERS_FIELD_NUMBER: _ClassVar[int]
    PEER_RATE_FIELD_NUMBER: _ClassVar[int]
    time: _timestamp_pb2.Timestamp
    kind: str
    target: RelationshipEndpoint
    subject: str
    to: str
    os: OsInfo
    outage: int
    lasts: int
    rate: float
    error_share: float
    latency: float
    peers: _containers.RepeatedCompositeFieldContainer[RelationshipEndpoint]
    peer_rate: float
    def __init__(self, time: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., kind: _Optional[str] = ..., target: _Optional[_Union[RelationshipEndpoint, _Mapping]] = ..., subject: _Optional[str] = ..., to: _Optional[str] = ..., os: _Optional[_Union[OsInfo, _Mapping]] = ..., outage: _Optional[int] = ..., lasts: _Optional[int] = ..., rate: _Optional[float] = ..., error_share: _Optional[float] = ..., latency: _Optional[float] = ..., peers: _Optional[_Iterable[_Union[RelationshipEndpoint, _Mapping]]] = ..., peer_rate: _Optional[float] = ..., **kwargs) -> None: ...

class Failure(_message.Message):
    __slots__ = ("id", "time", "kind", "subject", "targets", "state", "lead", "lasts", "error_share", "latency", "rate", "failover", "component", "feeds")
    ID_FIELD_NUMBER: _ClassVar[int]
    TIME_FIELD_NUMBER: _ClassVar[int]
    KIND_FIELD_NUMBER: _ClassVar[int]
    SUBJECT_FIELD_NUMBER: _ClassVar[int]
    TARGETS_FIELD_NUMBER: _ClassVar[int]
    STATE_FIELD_NUMBER: _ClassVar[int]
    LEAD_FIELD_NUMBER: _ClassVar[int]
    LASTS_FIELD_NUMBER: _ClassVar[int]
    ERROR_SHARE_FIELD_NUMBER: _ClassVar[int]
    LATENCY_FIELD_NUMBER: _ClassVar[int]
    RATE_FIELD_NUMBER: _ClassVar[int]
    FAILOVER_FIELD_NUMBER: _ClassVar[int]
    COMPONENT_FIELD_NUMBER: _ClassVar[int]
    FEEDS_FIELD_NUMBER: _ClassVar[int]
    id: str
    time: _timestamp_pb2.Timestamp
    kind: str
    subject: str
    targets: _containers.RepeatedCompositeFieldContainer[RelationshipEndpoint]
    state: str
    lead: int
    lasts: int
    error_share: float
    latency: float
    rate: float
    failover: int
    component: str
    feeds: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, id: _Optional[str] = ..., time: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., kind: _Optional[str] = ..., subject: _Optional[str] = ..., targets: _Optional[_Iterable[_Union[RelationshipEndpoint, _Mapping]]] = ..., state: _Optional[str] = ..., lead: _Optional[int] = ..., lasts: _Optional[int] = ..., error_share: _Optional[float] = ..., latency: _Optional[float] = ..., rate: _Optional[float] = ..., failover: _Optional[int] = ..., component: _Optional[str] = ..., feeds: _Optional[_Iterable[str]] = ...) -> None: ...

class Partition(_message.Message):
    __slots__ = ("instance", "machine_ids")
    INSTANCE_FIELD_NUMBER: _ClassVar[int]
    MACHINE_IDS_FIELD_NUMBER: _ClassVar[int]
    instance: str
    machine_ids: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, instance: _Optional[str] = ..., machine_ids: _Optional[_Iterable[str]] = ...) -> None: ...

class Relationship(_message.Message):
    __slots__ = ("type", "to", "requirement", "needed", "effect", "standby", "protocol", "transport", "port", "opened_by_target")
    TYPE_FIELD_NUMBER: _ClassVar[int]
    FROM_FIELD_NUMBER: _ClassVar[int]
    TO_FIELD_NUMBER: _ClassVar[int]
    REQUIREMENT_FIELD_NUMBER: _ClassVar[int]
    NEEDED_FIELD_NUMBER: _ClassVar[int]
    EFFECT_FIELD_NUMBER: _ClassVar[int]
    STANDBY_FIELD_NUMBER: _ClassVar[int]
    PROTOCOL_FIELD_NUMBER: _ClassVar[int]
    TRANSPORT_FIELD_NUMBER: _ClassVar[int]
    PORT_FIELD_NUMBER: _ClassVar[int]
    OPENED_BY_TARGET_FIELD_NUMBER: _ClassVar[int]
    type: str
    to: RelationshipEndpoint
    requirement: str
    needed: int
    effect: str
    standby: bool
    protocol: str
    transport: str
    port: int
    opened_by_target: bool
    def __init__(self, type: _Optional[str] = ..., to: _Optional[_Union[RelationshipEndpoint, _Mapping]] = ..., requirement: _Optional[str] = ..., needed: _Optional[int] = ..., effect: _Optional[str] = ..., standby: _Optional[bool] = ..., protocol: _Optional[str] = ..., transport: _Optional[str] = ..., port: _Optional[int] = ..., opened_by_target: _Optional[bool] = ..., **kwargs) -> None: ...

class RelationshipEndpoint(_message.Message):
    __slots__ = ("machine_id", "software")
    MACHINE_ID_FIELD_NUMBER: _ClassVar[int]
    SOFTWARE_FIELD_NUMBER: _ClassVar[int]
    machine_id: str
    software: str
    def __init__(self, machine_id: _Optional[str] = ..., software: _Optional[str] = ...) -> None: ...

class Directory(_message.Message):
    __slots__ = ("organizational_units", "domain_controllers", "computer_accounts", "ca_host")
    ORGANIZATIONAL_UNITS_FIELD_NUMBER: _ClassVar[int]
    DOMAIN_CONTROLLERS_FIELD_NUMBER: _ClassVar[int]
    COMPUTER_ACCOUNTS_FIELD_NUMBER: _ClassVar[int]
    CA_HOST_FIELD_NUMBER: _ClassVar[int]
    organizational_units: _containers.RepeatedCompositeFieldContainer[OrganizationalUnit]
    domain_controllers: _containers.RepeatedCompositeFieldContainer[DomainController]
    computer_accounts: _containers.RepeatedCompositeFieldContainer[ComputerAccount]
    ca_host: str
    def __init__(self, organizational_units: _Optional[_Iterable[_Union[OrganizationalUnit, _Mapping]]] = ..., domain_controllers: _Optional[_Iterable[_Union[DomainController, _Mapping]]] = ..., computer_accounts: _Optional[_Iterable[_Union[ComputerAccount, _Mapping]]] = ..., ca_host: _Optional[str] = ...) -> None: ...

class OrganizationalUnit(_message.Message):
    __slots__ = ("name", "dn")
    NAME_FIELD_NUMBER: _ClassVar[int]
    DN_FIELD_NUMBER: _ClassVar[int]
    name: str
    dn: str
    def __init__(self, name: _Optional[str] = ..., dn: _Optional[str] = ...) -> None: ...

class DomainController(_message.Message):
    __slots__ = ("hostname", "site", "global_catalog", "fsmo_roles", "dsa_guid")
    HOSTNAME_FIELD_NUMBER: _ClassVar[int]
    SITE_FIELD_NUMBER: _ClassVar[int]
    GLOBAL_CATALOG_FIELD_NUMBER: _ClassVar[int]
    FSMO_ROLES_FIELD_NUMBER: _ClassVar[int]
    DSA_GUID_FIELD_NUMBER: _ClassVar[int]
    hostname: str
    site: str
    global_catalog: bool
    fsmo_roles: _containers.RepeatedScalarFieldContainer[str]
    dsa_guid: str
    def __init__(self, hostname: _Optional[str] = ..., site: _Optional[str] = ..., global_catalog: _Optional[bool] = ..., fsmo_roles: _Optional[_Iterable[str]] = ..., dsa_guid: _Optional[str] = ...) -> None: ...

class ComputerAccount(_message.Message):
    __slots__ = ("hostname", "sam_account_name", "sid", "dn", "user_account_control", "primary_group_id", "service_principal_names")
    HOSTNAME_FIELD_NUMBER: _ClassVar[int]
    SAM_ACCOUNT_NAME_FIELD_NUMBER: _ClassVar[int]
    SID_FIELD_NUMBER: _ClassVar[int]
    DN_FIELD_NUMBER: _ClassVar[int]
    USER_ACCOUNT_CONTROL_FIELD_NUMBER: _ClassVar[int]
    PRIMARY_GROUP_ID_FIELD_NUMBER: _ClassVar[int]
    SERVICE_PRINCIPAL_NAMES_FIELD_NUMBER: _ClassVar[int]
    hostname: str
    sam_account_name: str
    sid: str
    dn: str
    user_account_control: int
    primary_group_id: int
    service_principal_names: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, hostname: _Optional[str] = ..., sam_account_name: _Optional[str] = ..., sid: _Optional[str] = ..., dn: _Optional[str] = ..., user_account_control: _Optional[int] = ..., primary_group_id: _Optional[int] = ..., service_principal_names: _Optional[_Iterable[str]] = ...) -> None: ...

class ServiceAccount(_message.Message):
    __slots__ = ("name", "kind", "hosts", "services", "applications", "owner", "sid", "dn", "user_account_control", "service_principal_names", "object_store")
    NAME_FIELD_NUMBER: _ClassVar[int]
    KIND_FIELD_NUMBER: _ClassVar[int]
    HOSTS_FIELD_NUMBER: _ClassVar[int]
    SERVICES_FIELD_NUMBER: _ClassVar[int]
    APPLICATIONS_FIELD_NUMBER: _ClassVar[int]
    OWNER_FIELD_NUMBER: _ClassVar[int]
    SID_FIELD_NUMBER: _ClassVar[int]
    DN_FIELD_NUMBER: _ClassVar[int]
    USER_ACCOUNT_CONTROL_FIELD_NUMBER: _ClassVar[int]
    SERVICE_PRINCIPAL_NAMES_FIELD_NUMBER: _ClassVar[int]
    OBJECT_STORE_FIELD_NUMBER: _ClassVar[int]
    name: str
    kind: str
    hosts: _containers.RepeatedScalarFieldContainer[str]
    services: _containers.RepeatedScalarFieldContainer[str]
    applications: _containers.RepeatedScalarFieldContainer[str]
    owner: str
    sid: str
    dn: str
    user_account_control: int
    service_principal_names: _containers.RepeatedScalarFieldContainer[str]
    object_store: str
    def __init__(self, name: _Optional[str] = ..., kind: _Optional[str] = ..., hosts: _Optional[_Iterable[str]] = ..., services: _Optional[_Iterable[str]] = ..., applications: _Optional[_Iterable[str]] = ..., owner: _Optional[str] = ..., sid: _Optional[str] = ..., dn: _Optional[str] = ..., user_account_control: _Optional[int] = ..., service_principal_names: _Optional[_Iterable[str]] = ..., object_store: _Optional[str] = ...) -> None: ...

class Credential(_message.Message):
    __slots__ = ("id", "kind", "account", "set_at", "due_at")
    ID_FIELD_NUMBER: _ClassVar[int]
    KIND_FIELD_NUMBER: _ClassVar[int]
    ACCOUNT_FIELD_NUMBER: _ClassVar[int]
    SET_AT_FIELD_NUMBER: _ClassVar[int]
    DUE_AT_FIELD_NUMBER: _ClassVar[int]
    id: str
    kind: str
    account: str
    set_at: _timestamp_pb2.Timestamp
    due_at: _timestamp_pb2.Timestamp
    def __init__(self, id: _Optional[str] = ..., kind: _Optional[str] = ..., account: _Optional[str] = ..., set_at: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., due_at: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ...) -> None: ...

class ServerCertificate(_message.Message):
    __slots__ = ("machine_id", "service", "application", "template", "owner", "cert")
    MACHINE_ID_FIELD_NUMBER: _ClassVar[int]
    SERVICE_FIELD_NUMBER: _ClassVar[int]
    APPLICATION_FIELD_NUMBER: _ClassVar[int]
    TEMPLATE_FIELD_NUMBER: _ClassVar[int]
    OWNER_FIELD_NUMBER: _ClassVar[int]
    CERT_FIELD_NUMBER: _ClassVar[int]
    machine_id: str
    service: str
    application: str
    template: str
    owner: str
    cert: Certificate
    def __init__(self, machine_id: _Optional[str] = ..., service: _Optional[str] = ..., application: _Optional[str] = ..., template: _Optional[str] = ..., owner: _Optional[str] = ..., cert: _Optional[_Union[Certificate, _Mapping]] = ...) -> None: ...

class AccessRole(_message.Message):
    __slots__ = ("object_store", "name", "members")
    OBJECT_STORE_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    MEMBERS_FIELD_NUMBER: _ClassVar[int]
    object_store: str
    name: str
    members: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, object_store: _Optional[str] = ..., name: _Optional[str] = ..., members: _Optional[_Iterable[str]] = ...) -> None: ...

class AccessPolicy(_message.Message):
    __slots__ = ("object_store", "vault", "grants")
    OBJECT_STORE_FIELD_NUMBER: _ClassVar[int]
    VAULT_FIELD_NUMBER: _ClassVar[int]
    GRANTS_FIELD_NUMBER: _ClassVar[int]
    object_store: str
    vault: str
    grants: _containers.RepeatedCompositeFieldContainer[AccessGrant]
    def __init__(self, object_store: _Optional[str] = ..., vault: _Optional[str] = ..., grants: _Optional[_Iterable[_Union[AccessGrant, _Mapping]]] = ...) -> None: ...

class AccessGrant(_message.Message):
    __slots__ = ("account", "permission")
    ACCOUNT_FIELD_NUMBER: _ClassVar[int]
    PERMISSION_FIELD_NUMBER: _ClassVar[int]
    account: str
    permission: str
    def __init__(self, account: _Optional[str] = ..., permission: _Optional[str] = ...) -> None: ...

class PhysicalLocation(_message.Message):
    __slots__ = ("site", "datacenter", "room", "row", "rack", "unit", "units")
    SITE_FIELD_NUMBER: _ClassVar[int]
    DATACENTER_FIELD_NUMBER: _ClassVar[int]
    ROOM_FIELD_NUMBER: _ClassVar[int]
    ROW_FIELD_NUMBER: _ClassVar[int]
    RACK_FIELD_NUMBER: _ClassVar[int]
    UNIT_FIELD_NUMBER: _ClassVar[int]
    UNITS_FIELD_NUMBER: _ClassVar[int]
    site: str
    datacenter: str
    room: str
    row: str
    rack: str
    unit: int
    units: int
    def __init__(self, site: _Optional[str] = ..., datacenter: _Optional[str] = ..., room: _Optional[str] = ..., row: _Optional[str] = ..., rack: _Optional[str] = ..., unit: _Optional[int] = ..., units: _Optional[int] = ...) -> None: ...

class Hardware(_message.Message):
    __slots__ = ("vendor", "model", "management_controller", "supplies_needed", "min_watts", "max_watts", "inlet_min_celsius", "inlet_max_celsius", "components")
    VENDOR_FIELD_NUMBER: _ClassVar[int]
    MODEL_FIELD_NUMBER: _ClassVar[int]
    MANAGEMENT_CONTROLLER_FIELD_NUMBER: _ClassVar[int]
    SUPPLIES_NEEDED_FIELD_NUMBER: _ClassVar[int]
    MIN_WATTS_FIELD_NUMBER: _ClassVar[int]
    MAX_WATTS_FIELD_NUMBER: _ClassVar[int]
    INLET_MIN_CELSIUS_FIELD_NUMBER: _ClassVar[int]
    INLET_MAX_CELSIUS_FIELD_NUMBER: _ClassVar[int]
    COMPONENTS_FIELD_NUMBER: _ClassVar[int]
    vendor: str
    model: str
    management_controller: str
    supplies_needed: int
    min_watts: float
    max_watts: float
    inlet_min_celsius: int
    inlet_max_celsius: int
    components: _containers.RepeatedCompositeFieldContainer[Component]
    def __init__(self, vendor: _Optional[str] = ..., model: _Optional[str] = ..., management_controller: _Optional[str] = ..., supplies_needed: _Optional[int] = ..., min_watts: _Optional[float] = ..., max_watts: _Optional[float] = ..., inlet_min_celsius: _Optional[int] = ..., inlet_max_celsius: _Optional[int] = ..., components: _Optional[_Iterable[_Union[Component, _Mapping]]] = ...) -> None: ...

class Component(_message.Message):
    __slots__ = ("id", "type", "name", "parent", "model", "feed", "watts", "bytes", "volts", "raid_level")
    ID_FIELD_NUMBER: _ClassVar[int]
    TYPE_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    PARENT_FIELD_NUMBER: _ClassVar[int]
    MODEL_FIELD_NUMBER: _ClassVar[int]
    FEED_FIELD_NUMBER: _ClassVar[int]
    WATTS_FIELD_NUMBER: _ClassVar[int]
    BYTES_FIELD_NUMBER: _ClassVar[int]
    VOLTS_FIELD_NUMBER: _ClassVar[int]
    RAID_LEVEL_FIELD_NUMBER: _ClassVar[int]
    id: str
    type: str
    name: str
    parent: str
    model: str
    feed: str
    watts: int
    bytes: int
    volts: int
    raid_level: str
    def __init__(self, id: _Optional[str] = ..., type: _Optional[str] = ..., name: _Optional[str] = ..., parent: _Optional[str] = ..., model: _Optional[str] = ..., feed: _Optional[str] = ..., watts: _Optional[int] = ..., bytes: _Optional[int] = ..., volts: _Optional[int] = ..., raid_level: _Optional[str] = ...) -> None: ...

class Site(_message.Message):
    __slots__ = ("name", "datacenters", "rooms")
    NAME_FIELD_NUMBER: _ClassVar[int]
    DATACENTERS_FIELD_NUMBER: _ClassVar[int]
    ROOMS_FIELD_NUMBER: _ClassVar[int]
    name: str
    datacenters: _containers.RepeatedCompositeFieldContainer[Datacenter]
    rooms: _containers.RepeatedCompositeFieldContainer[Room]
    def __init__(self, name: _Optional[str] = ..., datacenters: _Optional[_Iterable[_Union[Datacenter, _Mapping]]] = ..., rooms: _Optional[_Iterable[_Union[Room, _Mapping]]] = ...) -> None: ...

class Datacenter(_message.Message):
    __slots__ = ("name", "rooms")
    NAME_FIELD_NUMBER: _ClassVar[int]
    ROOMS_FIELD_NUMBER: _ClassVar[int]
    name: str
    rooms: _containers.RepeatedCompositeFieldContainer[Room]
    def __init__(self, name: _Optional[str] = ..., rooms: _Optional[_Iterable[_Union[Room, _Mapping]]] = ...) -> None: ...

class Room(_message.Message):
    __slots__ = ("name", "rows")
    NAME_FIELD_NUMBER: _ClassVar[int]
    ROWS_FIELD_NUMBER: _ClassVar[int]
    name: str
    rows: _containers.RepeatedCompositeFieldContainer[Row]
    def __init__(self, name: _Optional[str] = ..., rows: _Optional[_Iterable[_Union[Row, _Mapping]]] = ...) -> None: ...

class Row(_message.Message):
    __slots__ = ("name", "racks")
    NAME_FIELD_NUMBER: _ClassVar[int]
    RACKS_FIELD_NUMBER: _ClassVar[int]
    name: str
    racks: _containers.RepeatedCompositeFieldContainer[Rack]
    def __init__(self, name: _Optional[str] = ..., racks: _Optional[_Iterable[_Union[Rack, _Mapping]]] = ...) -> None: ...

class Rack(_message.Message):
    __slots__ = ("name", "units", "power_feeds")
    NAME_FIELD_NUMBER: _ClassVar[int]
    UNITS_FIELD_NUMBER: _ClassVar[int]
    POWER_FEEDS_FIELD_NUMBER: _ClassVar[int]
    name: str
    units: int
    power_feeds: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, name: _Optional[str] = ..., units: _Optional[int] = ..., power_feeds: _Optional[_Iterable[str]] = ...) -> None: ...

class TraceContext(_message.Message):
    __slots__ = ("traceparent", "tracestate")
    TRACEPARENT_FIELD_NUMBER: _ClassVar[int]
    TRACESTATE_FIELD_NUMBER: _ClassVar[int]
    traceparent: str
    tracestate: str
    def __init__(self, traceparent: _Optional[str] = ..., tracestate: _Optional[str] = ...) -> None: ...

class Domain(_message.Message):
    __slots__ = ("name", "netbios_name", "forest_name", "domain_sid", "functional_level", "sites", "ca", "type")
    NAME_FIELD_NUMBER: _ClassVar[int]
    NETBIOS_NAME_FIELD_NUMBER: _ClassVar[int]
    FOREST_NAME_FIELD_NUMBER: _ClassVar[int]
    DOMAIN_SID_FIELD_NUMBER: _ClassVar[int]
    FUNCTIONAL_LEVEL_FIELD_NUMBER: _ClassVar[int]
    SITES_FIELD_NUMBER: _ClassVar[int]
    CA_FIELD_NUMBER: _ClassVar[int]
    TYPE_FIELD_NUMBER: _ClassVar[int]
    name: str
    netbios_name: str
    forest_name: str
    domain_sid: str
    functional_level: str
    sites: _containers.RepeatedScalarFieldContainer[str]
    ca: CertAuthority
    type: str
    def __init__(self, name: _Optional[str] = ..., netbios_name: _Optional[str] = ..., forest_name: _Optional[str] = ..., domain_sid: _Optional[str] = ..., functional_level: _Optional[str] = ..., sites: _Optional[_Iterable[str]] = ..., ca: _Optional[_Union[CertAuthority, _Mapping]] = ..., type: _Optional[str] = ...) -> None: ...

class CertAuthority(_message.Message):
    __slots__ = ("common_name", "thumbprint", "serial_number", "valid_from", "valid_to", "crl_dist_point")
    COMMON_NAME_FIELD_NUMBER: _ClassVar[int]
    THUMBPRINT_FIELD_NUMBER: _ClassVar[int]
    SERIAL_NUMBER_FIELD_NUMBER: _ClassVar[int]
    VALID_FROM_FIELD_NUMBER: _ClassVar[int]
    VALID_TO_FIELD_NUMBER: _ClassVar[int]
    CRL_DIST_POINT_FIELD_NUMBER: _ClassVar[int]
    common_name: str
    thumbprint: str
    serial_number: str
    valid_from: _timestamp_pb2.Timestamp
    valid_to: _timestamp_pb2.Timestamp
    crl_dist_point: str
    def __init__(self, common_name: _Optional[str] = ..., thumbprint: _Optional[str] = ..., serial_number: _Optional[str] = ..., valid_from: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., valid_to: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., crl_dist_point: _Optional[str] = ...) -> None: ...

class Network(_message.Message):
    __slots__ = ("id", "name", "cidr", "ipv6_cidr", "gateway", "vlan", "dns_servers", "dhcp_enabled", "zone")
    ID_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    CIDR_FIELD_NUMBER: _ClassVar[int]
    IPV6_CIDR_FIELD_NUMBER: _ClassVar[int]
    GATEWAY_FIELD_NUMBER: _ClassVar[int]
    VLAN_FIELD_NUMBER: _ClassVar[int]
    DNS_SERVERS_FIELD_NUMBER: _ClassVar[int]
    DHCP_ENABLED_FIELD_NUMBER: _ClassVar[int]
    ZONE_FIELD_NUMBER: _ClassVar[int]
    id: str
    name: str
    cidr: str
    ipv6_cidr: str
    gateway: str
    vlan: int
    dns_servers: _containers.RepeatedScalarFieldContainer[str]
    dhcp_enabled: bool
    zone: str
    def __init__(self, id: _Optional[str] = ..., name: _Optional[str] = ..., cidr: _Optional[str] = ..., ipv6_cidr: _Optional[str] = ..., gateway: _Optional[str] = ..., vlan: _Optional[int] = ..., dns_servers: _Optional[_Iterable[str]] = ..., dhcp_enabled: _Optional[bool] = ..., zone: _Optional[str] = ...) -> None: ...

class User(_message.Message):
    __slots__ = ("first_name", "last_name", "username", "upn", "display_name", "email", "sid", "department", "title", "dn", "group_sids")
    FIRST_NAME_FIELD_NUMBER: _ClassVar[int]
    LAST_NAME_FIELD_NUMBER: _ClassVar[int]
    USERNAME_FIELD_NUMBER: _ClassVar[int]
    UPN_FIELD_NUMBER: _ClassVar[int]
    DISPLAY_NAME_FIELD_NUMBER: _ClassVar[int]
    EMAIL_FIELD_NUMBER: _ClassVar[int]
    SID_FIELD_NUMBER: _ClassVar[int]
    DEPARTMENT_FIELD_NUMBER: _ClassVar[int]
    TITLE_FIELD_NUMBER: _ClassVar[int]
    DN_FIELD_NUMBER: _ClassVar[int]
    GROUP_SIDS_FIELD_NUMBER: _ClassVar[int]
    first_name: str
    last_name: str
    username: str
    upn: str
    display_name: str
    email: str
    sid: str
    department: str
    title: str
    dn: str
    group_sids: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, first_name: _Optional[str] = ..., last_name: _Optional[str] = ..., username: _Optional[str] = ..., upn: _Optional[str] = ..., display_name: _Optional[str] = ..., email: _Optional[str] = ..., sid: _Optional[str] = ..., department: _Optional[str] = ..., title: _Optional[str] = ..., dn: _Optional[str] = ..., group_sids: _Optional[_Iterable[str]] = ...) -> None: ...

class Group(_message.Message):
    __slots__ = ("name", "sid", "dn", "scope", "type", "member_sids", "description")
    NAME_FIELD_NUMBER: _ClassVar[int]
    SID_FIELD_NUMBER: _ClassVar[int]
    DN_FIELD_NUMBER: _ClassVar[int]
    SCOPE_FIELD_NUMBER: _ClassVar[int]
    TYPE_FIELD_NUMBER: _ClassVar[int]
    MEMBER_SIDS_FIELD_NUMBER: _ClassVar[int]
    DESCRIPTION_FIELD_NUMBER: _ClassVar[int]
    name: str
    sid: str
    dn: str
    scope: str
    type: str
    member_sids: _containers.RepeatedScalarFieldContainer[str]
    description: str
    def __init__(self, name: _Optional[str] = ..., sid: _Optional[str] = ..., dn: _Optional[str] = ..., scope: _Optional[str] = ..., type: _Optional[str] = ..., member_sids: _Optional[_Iterable[str]] = ..., description: _Optional[str] = ...) -> None: ...

class System(_message.Message):
    __slots__ = ("hostname", "fqdn", "os_info", "host_id", "arch", "role", "tier", "domain", "ou_path", "cpu_cores", "memory_mb", "disk_gb", "interfaces", "cert", "image", "services", "applications", "built_for_apps", "location", "clock", "hardware")
    HOSTNAME_FIELD_NUMBER: _ClassVar[int]
    FQDN_FIELD_NUMBER: _ClassVar[int]
    OS_INFO_FIELD_NUMBER: _ClassVar[int]
    HOST_ID_FIELD_NUMBER: _ClassVar[int]
    ARCH_FIELD_NUMBER: _ClassVar[int]
    ROLE_FIELD_NUMBER: _ClassVar[int]
    TIER_FIELD_NUMBER: _ClassVar[int]
    DOMAIN_FIELD_NUMBER: _ClassVar[int]
    OU_PATH_FIELD_NUMBER: _ClassVar[int]
    CPU_CORES_FIELD_NUMBER: _ClassVar[int]
    MEMORY_MB_FIELD_NUMBER: _ClassVar[int]
    DISK_GB_FIELD_NUMBER: _ClassVar[int]
    INTERFACES_FIELD_NUMBER: _ClassVar[int]
    CERT_FIELD_NUMBER: _ClassVar[int]
    IMAGE_FIELD_NUMBER: _ClassVar[int]
    SERVICES_FIELD_NUMBER: _ClassVar[int]
    APPLICATIONS_FIELD_NUMBER: _ClassVar[int]
    BUILT_FOR_APPS_FIELD_NUMBER: _ClassVar[int]
    LOCATION_FIELD_NUMBER: _ClassVar[int]
    CLOCK_FIELD_NUMBER: _ClassVar[int]
    HARDWARE_FIELD_NUMBER: _ClassVar[int]
    hostname: str
    fqdn: str
    os_info: OsInfo
    host_id: str
    arch: str
    role: str
    tier: str
    domain: str
    ou_path: str
    cpu_cores: int
    memory_mb: int
    disk_gb: int
    interfaces: _containers.RepeatedCompositeFieldContainer[NetworkInterface]
    cert: Certificate
    image: HostImage
    services: _containers.RepeatedCompositeFieldContainer[Service]
    applications: _containers.RepeatedCompositeFieldContainer[Application]
    built_for_apps: bool
    location: PhysicalLocation
    clock: MachineClock
    hardware: Hardware
    def __init__(self, hostname: _Optional[str] = ..., fqdn: _Optional[str] = ..., os_info: _Optional[_Union[OsInfo, _Mapping]] = ..., host_id: _Optional[str] = ..., arch: _Optional[str] = ..., role: _Optional[str] = ..., tier: _Optional[str] = ..., domain: _Optional[str] = ..., ou_path: _Optional[str] = ..., cpu_cores: _Optional[int] = ..., memory_mb: _Optional[int] = ..., disk_gb: _Optional[int] = ..., interfaces: _Optional[_Iterable[_Union[NetworkInterface, _Mapping]]] = ..., cert: _Optional[_Union[Certificate, _Mapping]] = ..., image: _Optional[_Union[HostImage, _Mapping]] = ..., services: _Optional[_Iterable[_Union[Service, _Mapping]]] = ..., applications: _Optional[_Iterable[_Union[Application, _Mapping]]] = ..., built_for_apps: _Optional[bool] = ..., location: _Optional[_Union[PhysicalLocation, _Mapping]] = ..., clock: _Optional[_Union[MachineClock, _Mapping]] = ..., hardware: _Optional[_Union[Hardware, _Mapping]] = ...) -> None: ...

class TimeServer(_message.Message):
    __slots__ = ("hostname", "clock")
    HOSTNAME_FIELD_NUMBER: _ClassVar[int]
    CLOCK_FIELD_NUMBER: _ClassVar[int]
    hostname: str
    clock: MachineClock
    def __init__(self, hostname: _Optional[str] = ..., clock: _Optional[_Union[MachineClock, _Mapping]] = ...) -> None: ...

class MachineClock(_message.Message):
    __slots__ = ("upstream", "stratum", "poll_seconds", "offset_micros", "jitter_micros", "drift_ppb", "step_micros", "seed")
    UPSTREAM_FIELD_NUMBER: _ClassVar[int]
    STRATUM_FIELD_NUMBER: _ClassVar[int]
    POLL_SECONDS_FIELD_NUMBER: _ClassVar[int]
    OFFSET_MICROS_FIELD_NUMBER: _ClassVar[int]
    JITTER_MICROS_FIELD_NUMBER: _ClassVar[int]
    DRIFT_PPB_FIELD_NUMBER: _ClassVar[int]
    STEP_MICROS_FIELD_NUMBER: _ClassVar[int]
    SEED_FIELD_NUMBER: _ClassVar[int]
    upstream: str
    stratum: int
    poll_seconds: int
    offset_micros: int
    jitter_micros: int
    drift_ppb: int
    step_micros: int
    seed: int
    def __init__(self, upstream: _Optional[str] = ..., stratum: _Optional[int] = ..., poll_seconds: _Optional[int] = ..., offset_micros: _Optional[int] = ..., jitter_micros: _Optional[int] = ..., drift_ppb: _Optional[int] = ..., step_micros: _Optional[int] = ..., seed: _Optional[int] = ...) -> None: ...

class OsInfo(_message.Message):
    __slots__ = ("type", "name", "version", "build_id", "description")
    TYPE_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    VERSION_FIELD_NUMBER: _ClassVar[int]
    BUILD_ID_FIELD_NUMBER: _ClassVar[int]
    DESCRIPTION_FIELD_NUMBER: _ClassVar[int]
    type: str
    name: str
    version: str
    build_id: str
    description: str
    def __init__(self, type: _Optional[str] = ..., name: _Optional[str] = ..., version: _Optional[str] = ..., build_id: _Optional[str] = ..., description: _Optional[str] = ...) -> None: ...

class NetworkInterface(_message.Message):
    __slots__ = ("name", "ipv4", "ipv6", "mac_address", "subnet_id", "vlan")
    NAME_FIELD_NUMBER: _ClassVar[int]
    IPV4_FIELD_NUMBER: _ClassVar[int]
    IPV6_FIELD_NUMBER: _ClassVar[int]
    MAC_ADDRESS_FIELD_NUMBER: _ClassVar[int]
    SUBNET_ID_FIELD_NUMBER: _ClassVar[int]
    VLAN_FIELD_NUMBER: _ClassVar[int]
    name: str
    ipv4: str
    ipv6: str
    mac_address: str
    subnet_id: str
    vlan: int
    def __init__(self, name: _Optional[str] = ..., ipv4: _Optional[str] = ..., ipv6: _Optional[str] = ..., mac_address: _Optional[str] = ..., subnet_id: _Optional[str] = ..., vlan: _Optional[int] = ...) -> None: ...

class Certificate(_message.Message):
    __slots__ = ("subject_cn", "issuer", "serial_number", "thumbprint", "valid_from", "valid_to", "sans")
    SUBJECT_CN_FIELD_NUMBER: _ClassVar[int]
    ISSUER_FIELD_NUMBER: _ClassVar[int]
    SERIAL_NUMBER_FIELD_NUMBER: _ClassVar[int]
    THUMBPRINT_FIELD_NUMBER: _ClassVar[int]
    VALID_FROM_FIELD_NUMBER: _ClassVar[int]
    VALID_TO_FIELD_NUMBER: _ClassVar[int]
    SANS_FIELD_NUMBER: _ClassVar[int]
    subject_cn: str
    issuer: str
    serial_number: str
    thumbprint: str
    valid_from: _timestamp_pb2.Timestamp
    valid_to: _timestamp_pb2.Timestamp
    sans: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, subject_cn: _Optional[str] = ..., issuer: _Optional[str] = ..., serial_number: _Optional[str] = ..., thumbprint: _Optional[str] = ..., valid_from: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., valid_to: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., sans: _Optional[_Iterable[str]] = ...) -> None: ...

class HostImage(_message.Message):
    __slots__ = ("id", "name", "version")
    ID_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    VERSION_FIELD_NUMBER: _ClassVar[int]
    id: str
    name: str
    version: str
    def __init__(self, id: _Optional[str] = ..., name: _Optional[str] = ..., version: _Optional[str] = ...) -> None: ...

class Service(_message.Message):
    __slots__ = ("name", "display_name", "binary_path", "start_type", "account", "system_ref")
    NAME_FIELD_NUMBER: _ClassVar[int]
    DISPLAY_NAME_FIELD_NUMBER: _ClassVar[int]
    BINARY_PATH_FIELD_NUMBER: _ClassVar[int]
    START_TYPE_FIELD_NUMBER: _ClassVar[int]
    ACCOUNT_FIELD_NUMBER: _ClassVar[int]
    SYSTEM_REF_FIELD_NUMBER: _ClassVar[int]
    name: str
    display_name: str
    binary_path: str
    start_type: str
    account: str
    system_ref: str
    def __init__(self, name: _Optional[str] = ..., display_name: _Optional[str] = ..., binary_path: _Optional[str] = ..., start_type: _Optional[str] = ..., account: _Optional[str] = ..., system_ref: _Optional[str] = ...) -> None: ...

class Application(_message.Message):
    __slots__ = ("name", "version", "vendor", "install_path", "install_date", "system_ref")
    NAME_FIELD_NUMBER: _ClassVar[int]
    VERSION_FIELD_NUMBER: _ClassVar[int]
    VENDOR_FIELD_NUMBER: _ClassVar[int]
    INSTALL_PATH_FIELD_NUMBER: _ClassVar[int]
    INSTALL_DATE_FIELD_NUMBER: _ClassVar[int]
    SYSTEM_REF_FIELD_NUMBER: _ClassVar[int]
    name: str
    version: str
    vendor: str
    install_path: str
    install_date: str
    system_ref: str
    def __init__(self, name: _Optional[str] = ..., version: _Optional[str] = ..., vendor: _Optional[str] = ..., install_path: _Optional[str] = ..., install_date: _Optional[str] = ..., system_ref: _Optional[str] = ...) -> None: ...

class ApplianceOs(_message.Message):
    __slots__ = ("vendor", "family", "version")
    VENDOR_FIELD_NUMBER: _ClassVar[int]
    FAMILY_FIELD_NUMBER: _ClassVar[int]
    VERSION_FIELD_NUMBER: _ClassVar[int]
    vendor: str
    family: str
    version: str
    def __init__(self, vendor: _Optional[str] = ..., family: _Optional[str] = ..., version: _Optional[str] = ...) -> None: ...

class StorageSystem(_message.Message):
    __slots__ = ("vendor", "model", "serial", "os", "wwn", "iqn", "wwpn", "naa", "capacity", "controllers", "shelves", "drives", "admin_username", "management_interface", "location", "clock", "hardware")
    VENDOR_FIELD_NUMBER: _ClassVar[int]
    MODEL_FIELD_NUMBER: _ClassVar[int]
    SERIAL_FIELD_NUMBER: _ClassVar[int]
    OS_FIELD_NUMBER: _ClassVar[int]
    WWN_FIELD_NUMBER: _ClassVar[int]
    IQN_FIELD_NUMBER: _ClassVar[int]
    WWPN_FIELD_NUMBER: _ClassVar[int]
    NAA_FIELD_NUMBER: _ClassVar[int]
    CAPACITY_FIELD_NUMBER: _ClassVar[int]
    CONTROLLERS_FIELD_NUMBER: _ClassVar[int]
    SHELVES_FIELD_NUMBER: _ClassVar[int]
    DRIVES_FIELD_NUMBER: _ClassVar[int]
    ADMIN_USERNAME_FIELD_NUMBER: _ClassVar[int]
    MANAGEMENT_INTERFACE_FIELD_NUMBER: _ClassVar[int]
    LOCATION_FIELD_NUMBER: _ClassVar[int]
    CLOCK_FIELD_NUMBER: _ClassVar[int]
    HARDWARE_FIELD_NUMBER: _ClassVar[int]
    vendor: str
    model: str
    serial: str
    os: ApplianceOs
    wwn: str
    iqn: str
    wwpn: _containers.RepeatedScalarFieldContainer[str]
    naa: str
    capacity: StorageCapacity
    controllers: _containers.RepeatedCompositeFieldContainer[StorageController]
    shelves: _containers.RepeatedCompositeFieldContainer[StorageShelf]
    drives: _containers.RepeatedCompositeFieldContainer[StorageDrive]
    admin_username: str
    management_interface: NetworkInterface
    location: PhysicalLocation
    clock: MachineClock
    hardware: Hardware
    def __init__(self, vendor: _Optional[str] = ..., model: _Optional[str] = ..., serial: _Optional[str] = ..., os: _Optional[_Union[ApplianceOs, _Mapping]] = ..., wwn: _Optional[str] = ..., iqn: _Optional[str] = ..., wwpn: _Optional[_Iterable[str]] = ..., naa: _Optional[str] = ..., capacity: _Optional[_Union[StorageCapacity, _Mapping]] = ..., controllers: _Optional[_Iterable[_Union[StorageController, _Mapping]]] = ..., shelves: _Optional[_Iterable[_Union[StorageShelf, _Mapping]]] = ..., drives: _Optional[_Iterable[_Union[StorageDrive, _Mapping]]] = ..., admin_username: _Optional[str] = ..., management_interface: _Optional[_Union[NetworkInterface, _Mapping]] = ..., location: _Optional[_Union[PhysicalLocation, _Mapping]] = ..., clock: _Optional[_Union[MachineClock, _Mapping]] = ..., hardware: _Optional[_Union[Hardware, _Mapping]] = ...) -> None: ...

class StorageCapacity(_message.Message):
    __slots__ = ("raw_capacity_tb", "usable_capacity_tb", "effective_capacity_tb", "data_reduction_ratio")
    RAW_CAPACITY_TB_FIELD_NUMBER: _ClassVar[int]
    USABLE_CAPACITY_TB_FIELD_NUMBER: _ClassVar[int]
    EFFECTIVE_CAPACITY_TB_FIELD_NUMBER: _ClassVar[int]
    DATA_REDUCTION_RATIO_FIELD_NUMBER: _ClassVar[int]
    raw_capacity_tb: float
    usable_capacity_tb: float
    effective_capacity_tb: float
    data_reduction_ratio: float
    def __init__(self, raw_capacity_tb: _Optional[float] = ..., usable_capacity_tb: _Optional[float] = ..., effective_capacity_tb: _Optional[float] = ..., data_reduction_ratio: _Optional[float] = ...) -> None: ...

class StorageController(_message.Message):
    __slots__ = ("id", "serial", "role", "firmware_version")
    ID_FIELD_NUMBER: _ClassVar[int]
    SERIAL_FIELD_NUMBER: _ClassVar[int]
    ROLE_FIELD_NUMBER: _ClassVar[int]
    FIRMWARE_VERSION_FIELD_NUMBER: _ClassVar[int]
    id: str
    serial: str
    role: str
    firmware_version: str
    def __init__(self, id: _Optional[str] = ..., serial: _Optional[str] = ..., role: _Optional[str] = ..., firmware_version: _Optional[str] = ...) -> None: ...

class StorageShelf(_message.Message):
    __slots__ = ("id", "model", "drive_bays", "drives")
    ID_FIELD_NUMBER: _ClassVar[int]
    MODEL_FIELD_NUMBER: _ClassVar[int]
    DRIVE_BAYS_FIELD_NUMBER: _ClassVar[int]
    DRIVES_FIELD_NUMBER: _ClassVar[int]
    id: str
    model: str
    drive_bays: int
    drives: _containers.RepeatedCompositeFieldContainer[StorageDrive]
    def __init__(self, id: _Optional[str] = ..., model: _Optional[str] = ..., drive_bays: _Optional[int] = ..., drives: _Optional[_Iterable[_Union[StorageDrive, _Mapping]]] = ...) -> None: ...

class StorageDrive(_message.Message):
    __slots__ = ("slot", "type", "capacity_tb", "model", "serial")
    SLOT_FIELD_NUMBER: _ClassVar[int]
    TYPE_FIELD_NUMBER: _ClassVar[int]
    CAPACITY_TB_FIELD_NUMBER: _ClassVar[int]
    MODEL_FIELD_NUMBER: _ClassVar[int]
    SERIAL_FIELD_NUMBER: _ClassVar[int]
    slot: str
    type: str
    capacity_tb: float
    model: str
    serial: str
    def __init__(self, slot: _Optional[str] = ..., type: _Optional[str] = ..., capacity_tb: _Optional[float] = ..., model: _Optional[str] = ..., serial: _Optional[str] = ...) -> None: ...

class NetworkSystem(_message.Message):
    __slots__ = ("hostname", "fqdn", "vendor", "model", "serial", "os", "interfaces", "management_interface", "l2_switching", "l3_routing", "firewall", "load_balancing", "wireless", "admin_username", "vpn_termination", "wan_optimization", "proxy", "dpi", "location", "clock", "hardware")
    HOSTNAME_FIELD_NUMBER: _ClassVar[int]
    FQDN_FIELD_NUMBER: _ClassVar[int]
    VENDOR_FIELD_NUMBER: _ClassVar[int]
    MODEL_FIELD_NUMBER: _ClassVar[int]
    SERIAL_FIELD_NUMBER: _ClassVar[int]
    OS_FIELD_NUMBER: _ClassVar[int]
    INTERFACES_FIELD_NUMBER: _ClassVar[int]
    MANAGEMENT_INTERFACE_FIELD_NUMBER: _ClassVar[int]
    L2_SWITCHING_FIELD_NUMBER: _ClassVar[int]
    L3_ROUTING_FIELD_NUMBER: _ClassVar[int]
    FIREWALL_FIELD_NUMBER: _ClassVar[int]
    LOAD_BALANCING_FIELD_NUMBER: _ClassVar[int]
    WIRELESS_FIELD_NUMBER: _ClassVar[int]
    ADMIN_USERNAME_FIELD_NUMBER: _ClassVar[int]
    VPN_TERMINATION_FIELD_NUMBER: _ClassVar[int]
    WAN_OPTIMIZATION_FIELD_NUMBER: _ClassVar[int]
    PROXY_FIELD_NUMBER: _ClassVar[int]
    DPI_FIELD_NUMBER: _ClassVar[int]
    LOCATION_FIELD_NUMBER: _ClassVar[int]
    CLOCK_FIELD_NUMBER: _ClassVar[int]
    HARDWARE_FIELD_NUMBER: _ClassVar[int]
    hostname: str
    fqdn: str
    vendor: str
    model: str
    serial: str
    os: ApplianceOs
    interfaces: _containers.RepeatedCompositeFieldContainer[NetworkInterface]
    management_interface: NetworkInterface
    l2_switching: L2Switching
    l3_routing: L3Routing
    firewall: Firewall
    load_balancing: LoadBalancing
    wireless: Wireless
    admin_username: str
    vpn_termination: VpnTermination
    wan_optimization: WanOptimization
    proxy: Proxy
    dpi: Dpi
    location: PhysicalLocation
    clock: MachineClock
    hardware: Hardware
    def __init__(self, hostname: _Optional[str] = ..., fqdn: _Optional[str] = ..., vendor: _Optional[str] = ..., model: _Optional[str] = ..., serial: _Optional[str] = ..., os: _Optional[_Union[ApplianceOs, _Mapping]] = ..., interfaces: _Optional[_Iterable[_Union[NetworkInterface, _Mapping]]] = ..., management_interface: _Optional[_Union[NetworkInterface, _Mapping]] = ..., l2_switching: _Optional[_Union[L2Switching, _Mapping]] = ..., l3_routing: _Optional[_Union[L3Routing, _Mapping]] = ..., firewall: _Optional[_Union[Firewall, _Mapping]] = ..., load_balancing: _Optional[_Union[LoadBalancing, _Mapping]] = ..., wireless: _Optional[_Union[Wireless, _Mapping]] = ..., admin_username: _Optional[str] = ..., vpn_termination: _Optional[_Union[VpnTermination, _Mapping]] = ..., wan_optimization: _Optional[_Union[WanOptimization, _Mapping]] = ..., proxy: _Optional[_Union[Proxy, _Mapping]] = ..., dpi: _Optional[_Union[Dpi, _Mapping]] = ..., location: _Optional[_Union[PhysicalLocation, _Mapping]] = ..., clock: _Optional[_Union[MachineClock, _Mapping]] = ..., hardware: _Optional[_Union[Hardware, _Mapping]] = ...) -> None: ...

class L2Switching(_message.Message):
    __slots__ = ("vlan_count", "mac_table_size", "stp_mode")
    VLAN_COUNT_FIELD_NUMBER: _ClassVar[int]
    MAC_TABLE_SIZE_FIELD_NUMBER: _ClassVar[int]
    STP_MODE_FIELD_NUMBER: _ClassVar[int]
    vlan_count: int
    mac_table_size: int
    stp_mode: str
    def __init__(self, vlan_count: _Optional[int] = ..., mac_table_size: _Optional[int] = ..., stp_mode: _Optional[str] = ...) -> None: ...

class L3Routing(_message.Message):
    __slots__ = ("protocols", "fib_size", "bgp_enabled", "ospf_enabled")
    PROTOCOLS_FIELD_NUMBER: _ClassVar[int]
    FIB_SIZE_FIELD_NUMBER: _ClassVar[int]
    BGP_ENABLED_FIELD_NUMBER: _ClassVar[int]
    OSPF_ENABLED_FIELD_NUMBER: _ClassVar[int]
    protocols: _containers.RepeatedScalarFieldContainer[str]
    fib_size: int
    bgp_enabled: bool
    ospf_enabled: bool
    def __init__(self, protocols: _Optional[_Iterable[str]] = ..., fib_size: _Optional[int] = ..., bgp_enabled: _Optional[bool] = ..., ospf_enabled: _Optional[bool] = ...) -> None: ...

class Firewall(_message.Message):
    __slots__ = ("rule_count", "nat", "vpn_termination", "stateful_inspection")
    RULE_COUNT_FIELD_NUMBER: _ClassVar[int]
    NAT_FIELD_NUMBER: _ClassVar[int]
    VPN_TERMINATION_FIELD_NUMBER: _ClassVar[int]
    STATEFUL_INSPECTION_FIELD_NUMBER: _ClassVar[int]
    rule_count: int
    nat: bool
    vpn_termination: bool
    stateful_inspection: bool
    def __init__(self, rule_count: _Optional[int] = ..., nat: _Optional[bool] = ..., vpn_termination: _Optional[bool] = ..., stateful_inspection: _Optional[bool] = ...) -> None: ...

class LoadBalancing(_message.Message):
    __slots__ = ("virtual_servers", "pool_members", "persistence", "ssl_offload")
    VIRTUAL_SERVERS_FIELD_NUMBER: _ClassVar[int]
    POOL_MEMBERS_FIELD_NUMBER: _ClassVar[int]
    PERSISTENCE_FIELD_NUMBER: _ClassVar[int]
    SSL_OFFLOAD_FIELD_NUMBER: _ClassVar[int]
    virtual_servers: int
    pool_members: int
    persistence: str
    ssl_offload: bool
    def __init__(self, virtual_servers: _Optional[int] = ..., pool_members: _Optional[int] = ..., persistence: _Optional[str] = ..., ssl_offload: _Optional[bool] = ...) -> None: ...

class Wireless(_message.Message):
    __slots__ = ("radio_count", "controller_mode", "max_aps")
    RADIO_COUNT_FIELD_NUMBER: _ClassVar[int]
    CONTROLLER_MODE_FIELD_NUMBER: _ClassVar[int]
    MAX_APS_FIELD_NUMBER: _ClassVar[int]
    radio_count: int
    controller_mode: str
    max_aps: int
    def __init__(self, radio_count: _Optional[int] = ..., controller_mode: _Optional[str] = ..., max_aps: _Optional[int] = ...) -> None: ...

class VpnTermination(_message.Message):
    __slots__ = ("protocols", "site_to_site_tunnels", "remote_access_users")
    PROTOCOLS_FIELD_NUMBER: _ClassVar[int]
    SITE_TO_SITE_TUNNELS_FIELD_NUMBER: _ClassVar[int]
    REMOTE_ACCESS_USERS_FIELD_NUMBER: _ClassVar[int]
    protocols: _containers.RepeatedScalarFieldContainer[str]
    site_to_site_tunnels: int
    remote_access_users: int
    def __init__(self, protocols: _Optional[_Iterable[str]] = ..., site_to_site_tunnels: _Optional[int] = ..., remote_access_users: _Optional[int] = ...) -> None: ...

class WanOptimization(_message.Message):
    __slots__ = ("compression", "deduplication")
    COMPRESSION_FIELD_NUMBER: _ClassVar[int]
    DEDUPLICATION_FIELD_NUMBER: _ClassVar[int]
    compression: bool
    deduplication: bool
    def __init__(self, compression: _Optional[bool] = ..., deduplication: _Optional[bool] = ...) -> None: ...

class Proxy(_message.Message):
    __slots__ = ("forward", "reverse")
    FORWARD_FIELD_NUMBER: _ClassVar[int]
    REVERSE_FIELD_NUMBER: _ClassVar[int]
    forward: bool
    reverse: bool
    def __init__(self, forward: _Optional[bool] = ..., reverse: _Optional[bool] = ...) -> None: ...

class Dpi(_message.Message):
    __slots__ = ("engine",)
    ENGINE_FIELD_NUMBER: _ClassVar[int]
    engine: str
    def __init__(self, engine: _Optional[str] = ...) -> None: ...

class ObjectStore(_message.Message):
    __slots__ = ("hostname", "fqdn", "vendor", "model", "os", "s3_endpoint", "buckets", "capacity", "nodes", "management_interface", "location", "clock")
    HOSTNAME_FIELD_NUMBER: _ClassVar[int]
    FQDN_FIELD_NUMBER: _ClassVar[int]
    VENDOR_FIELD_NUMBER: _ClassVar[int]
    MODEL_FIELD_NUMBER: _ClassVar[int]
    OS_FIELD_NUMBER: _ClassVar[int]
    S3_ENDPOINT_FIELD_NUMBER: _ClassVar[int]
    BUCKETS_FIELD_NUMBER: _ClassVar[int]
    CAPACITY_FIELD_NUMBER: _ClassVar[int]
    NODES_FIELD_NUMBER: _ClassVar[int]
    MANAGEMENT_INTERFACE_FIELD_NUMBER: _ClassVar[int]
    LOCATION_FIELD_NUMBER: _ClassVar[int]
    CLOCK_FIELD_NUMBER: _ClassVar[int]
    hostname: str
    fqdn: str
    vendor: str
    model: str
    os: ApplianceOs
    s3_endpoint: str
    buckets: int
    capacity: StorageCapacity
    nodes: _containers.RepeatedCompositeFieldContainer[ObjectStoreNode]
    management_interface: NetworkInterface
    location: PhysicalLocation
    clock: MachineClock
    def __init__(self, hostname: _Optional[str] = ..., fqdn: _Optional[str] = ..., vendor: _Optional[str] = ..., model: _Optional[str] = ..., os: _Optional[_Union[ApplianceOs, _Mapping]] = ..., s3_endpoint: _Optional[str] = ..., buckets: _Optional[int] = ..., capacity: _Optional[_Union[StorageCapacity, _Mapping]] = ..., nodes: _Optional[_Iterable[_Union[ObjectStoreNode, _Mapping]]] = ..., management_interface: _Optional[_Union[NetworkInterface, _Mapping]] = ..., location: _Optional[_Union[PhysicalLocation, _Mapping]] = ..., clock: _Optional[_Union[MachineClock, _Mapping]] = ...) -> None: ...

class ObjectStoreNode(_message.Message):
    __slots__ = ("name", "drives", "location", "hardware")
    NAME_FIELD_NUMBER: _ClassVar[int]
    DRIVES_FIELD_NUMBER: _ClassVar[int]
    LOCATION_FIELD_NUMBER: _ClassVar[int]
    HARDWARE_FIELD_NUMBER: _ClassVar[int]
    name: str
    drives: int
    location: PhysicalLocation
    hardware: Hardware
    def __init__(self, name: _Optional[str] = ..., drives: _Optional[int] = ..., location: _Optional[_Union[PhysicalLocation, _Mapping]] = ..., hardware: _Optional[_Union[Hardware, _Mapping]] = ...) -> None: ...

class BackupAppliance(_message.Message):
    __slots__ = ("hostname", "fqdn", "vendor", "model", "serial", "os", "protocols", "capacity", "management_interface", "location", "clock", "hardware")
    HOSTNAME_FIELD_NUMBER: _ClassVar[int]
    FQDN_FIELD_NUMBER: _ClassVar[int]
    VENDOR_FIELD_NUMBER: _ClassVar[int]
    MODEL_FIELD_NUMBER: _ClassVar[int]
    SERIAL_FIELD_NUMBER: _ClassVar[int]
    OS_FIELD_NUMBER: _ClassVar[int]
    PROTOCOLS_FIELD_NUMBER: _ClassVar[int]
    CAPACITY_FIELD_NUMBER: _ClassVar[int]
    MANAGEMENT_INTERFACE_FIELD_NUMBER: _ClassVar[int]
    LOCATION_FIELD_NUMBER: _ClassVar[int]
    CLOCK_FIELD_NUMBER: _ClassVar[int]
    HARDWARE_FIELD_NUMBER: _ClassVar[int]
    hostname: str
    fqdn: str
    vendor: str
    model: str
    serial: str
    os: ApplianceOs
    protocols: _containers.RepeatedScalarFieldContainer[str]
    capacity: StorageCapacity
    management_interface: NetworkInterface
    location: PhysicalLocation
    clock: MachineClock
    hardware: Hardware
    def __init__(self, hostname: _Optional[str] = ..., fqdn: _Optional[str] = ..., vendor: _Optional[str] = ..., model: _Optional[str] = ..., serial: _Optional[str] = ..., os: _Optional[_Union[ApplianceOs, _Mapping]] = ..., protocols: _Optional[_Iterable[str]] = ..., capacity: _Optional[_Union[StorageCapacity, _Mapping]] = ..., management_interface: _Optional[_Union[NetworkInterface, _Mapping]] = ..., location: _Optional[_Union[PhysicalLocation, _Mapping]] = ..., clock: _Optional[_Union[MachineClock, _Mapping]] = ..., hardware: _Optional[_Union[Hardware, _Mapping]] = ...) -> None: ...

class HciNode(_message.Message):
    __slots__ = ("hostname", "fqdn", "vendor", "model", "serial", "cluster_name", "max_cluster_nodes", "max_failed_nodes", "os", "hypervisor", "cpu_cores", "memory_gb", "drives", "management_interface", "location", "clock", "hardware")
    HOSTNAME_FIELD_NUMBER: _ClassVar[int]
    FQDN_FIELD_NUMBER: _ClassVar[int]
    VENDOR_FIELD_NUMBER: _ClassVar[int]
    MODEL_FIELD_NUMBER: _ClassVar[int]
    SERIAL_FIELD_NUMBER: _ClassVar[int]
    CLUSTER_NAME_FIELD_NUMBER: _ClassVar[int]
    MAX_CLUSTER_NODES_FIELD_NUMBER: _ClassVar[int]
    MAX_FAILED_NODES_FIELD_NUMBER: _ClassVar[int]
    OS_FIELD_NUMBER: _ClassVar[int]
    HYPERVISOR_FIELD_NUMBER: _ClassVar[int]
    CPU_CORES_FIELD_NUMBER: _ClassVar[int]
    MEMORY_GB_FIELD_NUMBER: _ClassVar[int]
    DRIVES_FIELD_NUMBER: _ClassVar[int]
    MANAGEMENT_INTERFACE_FIELD_NUMBER: _ClassVar[int]
    LOCATION_FIELD_NUMBER: _ClassVar[int]
    CLOCK_FIELD_NUMBER: _ClassVar[int]
    HARDWARE_FIELD_NUMBER: _ClassVar[int]
    hostname: str
    fqdn: str
    vendor: str
    model: str
    serial: str
    cluster_name: str
    max_cluster_nodes: int
    max_failed_nodes: int
    os: ApplianceOs
    hypervisor: OsInfo
    cpu_cores: int
    memory_gb: int
    drives: _containers.RepeatedCompositeFieldContainer[StorageDrive]
    management_interface: NetworkInterface
    location: PhysicalLocation
    clock: MachineClock
    hardware: Hardware
    def __init__(self, hostname: _Optional[str] = ..., fqdn: _Optional[str] = ..., vendor: _Optional[str] = ..., model: _Optional[str] = ..., serial: _Optional[str] = ..., cluster_name: _Optional[str] = ..., max_cluster_nodes: _Optional[int] = ..., max_failed_nodes: _Optional[int] = ..., os: _Optional[_Union[ApplianceOs, _Mapping]] = ..., hypervisor: _Optional[_Union[OsInfo, _Mapping]] = ..., cpu_cores: _Optional[int] = ..., memory_gb: _Optional[int] = ..., drives: _Optional[_Iterable[_Union[StorageDrive, _Mapping]]] = ..., management_interface: _Optional[_Union[NetworkInterface, _Mapping]] = ..., location: _Optional[_Union[PhysicalLocation, _Mapping]] = ..., clock: _Optional[_Union[MachineClock, _Mapping]] = ..., hardware: _Optional[_Union[Hardware, _Mapping]] = ...) -> None: ...

class Mainframe(_message.Message):
    __slots__ = ("hostname", "fqdn", "vendor", "machine_type", "model", "capacity_model", "serial", "cps", "ziips", "ifls", "memory_gb", "sysplex", "lpars", "management_interface", "location", "clock", "hardware")
    HOSTNAME_FIELD_NUMBER: _ClassVar[int]
    FQDN_FIELD_NUMBER: _ClassVar[int]
    VENDOR_FIELD_NUMBER: _ClassVar[int]
    MACHINE_TYPE_FIELD_NUMBER: _ClassVar[int]
    MODEL_FIELD_NUMBER: _ClassVar[int]
    CAPACITY_MODEL_FIELD_NUMBER: _ClassVar[int]
    SERIAL_FIELD_NUMBER: _ClassVar[int]
    CPS_FIELD_NUMBER: _ClassVar[int]
    ZIIPS_FIELD_NUMBER: _ClassVar[int]
    IFLS_FIELD_NUMBER: _ClassVar[int]
    MEMORY_GB_FIELD_NUMBER: _ClassVar[int]
    SYSPLEX_FIELD_NUMBER: _ClassVar[int]
    LPARS_FIELD_NUMBER: _ClassVar[int]
    MANAGEMENT_INTERFACE_FIELD_NUMBER: _ClassVar[int]
    LOCATION_FIELD_NUMBER: _ClassVar[int]
    CLOCK_FIELD_NUMBER: _ClassVar[int]
    HARDWARE_FIELD_NUMBER: _ClassVar[int]
    hostname: str
    fqdn: str
    vendor: str
    machine_type: str
    model: str
    capacity_model: str
    serial: str
    cps: int
    ziips: int
    ifls: int
    memory_gb: int
    sysplex: str
    lpars: _containers.RepeatedCompositeFieldContainer[Lpar]
    management_interface: NetworkInterface
    location: PhysicalLocation
    clock: MachineClock
    hardware: Hardware
    def __init__(self, hostname: _Optional[str] = ..., fqdn: _Optional[str] = ..., vendor: _Optional[str] = ..., machine_type: _Optional[str] = ..., model: _Optional[str] = ..., capacity_model: _Optional[str] = ..., serial: _Optional[str] = ..., cps: _Optional[int] = ..., ziips: _Optional[int] = ..., ifls: _Optional[int] = ..., memory_gb: _Optional[int] = ..., sysplex: _Optional[str] = ..., lpars: _Optional[_Iterable[_Union[Lpar, _Mapping]]] = ..., management_interface: _Optional[_Union[NetworkInterface, _Mapping]] = ..., location: _Optional[_Union[PhysicalLocation, _Mapping]] = ..., clock: _Optional[_Union[MachineClock, _Mapping]] = ..., hardware: _Optional[_Union[Hardware, _Mapping]] = ...) -> None: ...

class Lpar(_message.Message):
    __slots__ = ("name", "os", "logical_processors", "memory_gb")
    NAME_FIELD_NUMBER: _ClassVar[int]
    OS_FIELD_NUMBER: _ClassVar[int]
    LOGICAL_PROCESSORS_FIELD_NUMBER: _ClassVar[int]
    MEMORY_GB_FIELD_NUMBER: _ClassVar[int]
    name: str
    os: ApplianceOs
    logical_processors: int
    memory_gb: int
    def __init__(self, name: _Optional[str] = ..., os: _Optional[_Union[ApplianceOs, _Mapping]] = ..., logical_processors: _Optional[int] = ..., memory_gb: _Optional[int] = ...) -> None: ...

class EdgeGateway(_message.Message):
    __slots__ = ("hostname", "fqdn", "vendor", "model", "serial", "os", "protocols", "uplink", "management_interface", "location", "clock", "hardware")
    HOSTNAME_FIELD_NUMBER: _ClassVar[int]
    FQDN_FIELD_NUMBER: _ClassVar[int]
    VENDOR_FIELD_NUMBER: _ClassVar[int]
    MODEL_FIELD_NUMBER: _ClassVar[int]
    SERIAL_FIELD_NUMBER: _ClassVar[int]
    OS_FIELD_NUMBER: _ClassVar[int]
    PROTOCOLS_FIELD_NUMBER: _ClassVar[int]
    UPLINK_FIELD_NUMBER: _ClassVar[int]
    MANAGEMENT_INTERFACE_FIELD_NUMBER: _ClassVar[int]
    LOCATION_FIELD_NUMBER: _ClassVar[int]
    CLOCK_FIELD_NUMBER: _ClassVar[int]
    HARDWARE_FIELD_NUMBER: _ClassVar[int]
    hostname: str
    fqdn: str
    vendor: str
    model: str
    serial: str
    os: ApplianceOs
    protocols: _containers.RepeatedScalarFieldContainer[str]
    uplink: str
    management_interface: NetworkInterface
    location: PhysicalLocation
    clock: MachineClock
    hardware: Hardware
    def __init__(self, hostname: _Optional[str] = ..., fqdn: _Optional[str] = ..., vendor: _Optional[str] = ..., model: _Optional[str] = ..., serial: _Optional[str] = ..., os: _Optional[_Union[ApplianceOs, _Mapping]] = ..., protocols: _Optional[_Iterable[str]] = ..., uplink: _Optional[str] = ..., management_interface: _Optional[_Union[NetworkInterface, _Mapping]] = ..., location: _Optional[_Union[PhysicalLocation, _Mapping]] = ..., clock: _Optional[_Union[MachineClock, _Mapping]] = ..., hardware: _Optional[_Union[Hardware, _Mapping]] = ...) -> None: ...
