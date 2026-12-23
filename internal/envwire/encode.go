package envwire

import (
	"bytes"
	"fmt"

	"github.com/observiq/blitz/internal/datagen"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	"google.golang.org/protobuf/types/known/anypb"
)

type encoder struct {
	converter
	users map[string]*datagen.UserIdentity
}

// username is the wire reference to a user of the environment. A reference the
// reader could not resolve to the same user is an error, not a silent loss.
func (e *encoder) username(name string, u *datagen.UserIdentity) string {
	if u == nil {
		return ""
	}
	if u.Username == "" || e.users[u.Username] != u {
		e.fail(fmt.Errorf("%s: %q does not name a user in this environment", name, u.Username))
	}
	return u.Username
}

func (e *encoder) environment(env *datagen.Environment) *environmentv1.Environment {
	c := &e.converter
	return &environmentv1.Environment{
		SchemaVersion:  SchemaVersion,
		Domain:         optional(env.Domain, e.domain),
		Networks:       pointers(c, "networks", env.Networks, encodeNetwork),
		Users:          pointers(c, "users", env.Users, encodeUser),
		Groups:         pointers(c, "groups", env.Groups, encodeGroup),
		Systems:        pointers(c, "systems", env.Systems, e.system),
		StorageSystems: pointers(c, "storage_systems", env.StorageSystems, e.storageSystem),
		NetworkSystems: pointers(c, "network_systems", env.NetworkSystems, e.networkSystem),

		ObjectStores:     pointers(c, "object_stores", env.ObjectStores, encodeObjectStore),
		BackupAppliances: pointers(c, "backup_appliances", env.BackupAppliances, encodeBackupAppliance),
		HciNodes:         pointers(c, "hci_nodes", env.HCINodes, encodeHCINode),
		Mainframes:       pointers(c, "mainframes", env.Mainframes, encodeMainframe),
		EdgeGateways:     pointers(c, "edge_gateways", env.EdgeGateways, encodeEdgeGateway),

		Sites:       pointers(c, "sites", env.Sites, e.site),
		TimeServers: pointers(c, "time_servers", env.TimeServers, encodeTimeServer),
		Start:       e.timestamp("start", env.Start),

		Directory:       optional(env.Directory, e.directory),
		ServiceAccounts: pointers(c, "service_accounts", env.ServiceAccounts, encodeServiceAccount),
		Credentials:     pointers(c, "credentials", env.Credentials, e.credential),
		Certificates:    pointers(c, "certificates", env.Certificates, e.serverCertificate),
		AccessRoles:     pointers(c, "access_roles", env.AccessRoles, encodeAccessRole),
		AccessPolicies:  pointers(c, "access_policies", env.AccessPolicies, encodeAccessPolicy),
		DnsSuffix:       env.DNSSuffix,

		Relationships: pointers(c, "relationships", env.Relationships, encodeRelationship),

		ChangeEvents: pointers(c, "change_events", env.ChangeEvents, e.changeEvent),
		UserPrograms: pointers(c, "user_programs", env.UserPrograms, encodeUserProgram),
		Failures:     pointers(c, "failures", env.Failures, e.failure),
		Partitions:   pointers(c, "partitions", env.Partitions, encodePartition),
		Traffic:      optional(env.Traffic, e.traffic),

		ExtraIdentities: pointers(c, "extra_identities", env.ExtraIdentities, encodeExtraIdentity),
	}
}

func encodeExtraIdentity(x *datagen.ExtraIdentity) *anypb.Any {
	return &anypb.Any{TypeUrl: x.TypeURL, Value: bytes.Clone(x.Value)}
}

func (e *encoder) domain(d *datagen.DomainIdentity) *environmentv1.Domain {
	return &environmentv1.Domain{
		Name:            d.Name,
		NetbiosName:     d.NetBIOSName,
		ForestName:      d.ForestName,
		DomainSid:       d.DomainSID,
		FunctionalLevel: d.FunctionalLevel,
		Sites:           texts(d.Sites),
		Ca:              optional(d.CA, e.certAuthority),
		Type:            string(d.Type),
	}
}

func (e *encoder) certAuthority(ca *datagen.CertAuthority) *environmentv1.CertAuthority {
	return &environmentv1.CertAuthority{
		CommonName:   ca.CommonName,
		Thumbprint:   ca.Thumbprint,
		SerialNumber: ca.SerialNumber,
		ValidFrom:    e.timestamp("ca.valid_from", ca.ValidFrom),
		ValidTo:      e.timestamp("ca.valid_to", ca.ValidTo),
		CrlDistPoint: ca.CRLDistPoint,
	}
}

func encodeNetwork(n *datagen.NetworkIdentity) *environmentv1.Network {
	return &environmentv1.Network{
		Id:          n.ID,
		Name:        n.Name,
		Cidr:        n.CIDR,
		Ipv6Cidr:    n.IPv6CIDR,
		Gateway:     n.Gateway,
		Vlan:        int64(n.VLAN),
		DnsServers:  texts(n.DNSServers),
		DhcpEnabled: n.DHCPEnabled,
		Zone:        n.Zone,
	}
}

func encodeUser(u *datagen.UserIdentity) *environmentv1.User {
	return &environmentv1.User{
		FirstName:   u.FirstName,
		LastName:    u.LastName,
		Username:    u.Username,
		Upn:         u.UPN,
		DisplayName: u.DisplayName,
		Email:       u.Email,
		Sid:         u.SID,
		Department:  u.Department,
		Title:       u.Title,
		Dn:          u.DN,
		GroupSids:   texts(u.GroupSIDs),
	}
}

func encodeGroup(g *datagen.GroupIdentity) *environmentv1.Group {
	return &environmentv1.Group{
		Name:        g.Name,
		Sid:         g.SID,
		Dn:          g.DN,
		Scope:       string(g.Scope),
		Type:        string(g.Type),
		MemberSids:  texts(g.MemberSIDs),
		Description: g.Description,
	}
}

func (e *encoder) system(s *datagen.SystemIdentity) *environmentv1.System {
	c := &e.converter
	return &environmentv1.System{
		Hostname:     s.Hostname,
		Fqdn:         s.FQDN,
		OsInfo:       encodeOSInfo(&s.OSInfo),
		HostId:       s.HostID,
		Arch:         string(s.Arch),
		Role:         string(s.Role),
		Tier:         string(s.Tier),
		Domain:       s.Domain,
		OuPath:       s.OUPath,
		CpuCores:     int64(s.CPUCores),
		MemoryMb:     int64(s.MemoryMB),
		DiskGb:       int64(s.DiskGB),
		Interfaces:   values(s.Interfaces, encodeInterface),
		Cert:         optional(s.Cert, e.certificate),
		Image:        optional(s.Image, encodeHostImage),
		Services:     pointers(c, "services", s.Services, encodeService),
		Applications: pointers(c, "applications", s.Applications, encodeApplication),
		BuiltForApps: s.BuiltForApps,
		Clock:        optional(s.Clock, encodeMachineClock),
		Location:     optional(s.Location, encodeLocation),
		Hardware:     optional(s.Hardware, encodeHardware),
	}
}

func encodeTimeServer(s *datagen.TimeServer) *environmentv1.TimeServer {
	return &environmentv1.TimeServer{Hostname: s.Hostname, Clock: optional(s.Clock, encodeMachineClock)}
}

func encodeMachineClock(m *datagen.MachineClock) *environmentv1.MachineClock {
	return &environmentv1.MachineClock{
		Upstream:     m.Upstream,
		Stratum:      int64(m.Stratum),
		PollSeconds:  int64(m.PollSeconds),
		OffsetMicros: int64(m.OffsetMicros),
		JitterMicros: int64(m.JitterMicros),
		DriftPpb:     int64(m.DriftPPB),
		StepMicros:   int64(m.StepMicros),
		Seed:         m.Seed,
	}
}

func encodeOSInfo(o *datagen.OSInfo) *environmentv1.OsInfo {
	return &environmentv1.OsInfo{
		Type:        string(o.Type),
		Name:        o.Name,
		Version:     o.Version,
		BuildId:     o.BuildID,
		Description: o.Description,
	}
}

func encodeInterface(i *datagen.NetworkInterface) *environmentv1.NetworkInterface {
	return &environmentv1.NetworkInterface{
		Name:       i.Name,
		Ipv4:       i.IPv4,
		Ipv6:       i.IPv6,
		MacAddress: i.MACAddress,
		SubnetId:   i.SubnetID,
		Vlan:       int64(i.VLAN),
	}
}

func (e *encoder) certificate(c *datagen.CertInfo) *environmentv1.Certificate {
	return &environmentv1.Certificate{
		SubjectCn:    c.SubjectCN,
		Issuer:       c.Issuer,
		SerialNumber: c.SerialNumber,
		Thumbprint:   c.Thumbprint,
		ValidFrom:    e.timestamp("cert.valid_from", c.ValidFrom),
		ValidTo:      e.timestamp("cert.valid_to", c.ValidTo),
		Sans:         texts(c.SANs),
	}
}

func encodeHostImage(i *datagen.HostImage) *environmentv1.HostImage {
	return &environmentv1.HostImage{Id: i.ID, Name: i.Name, Version: i.Version}
}

func encodeService(s *datagen.ServiceIdentity) *environmentv1.Service {
	return &environmentv1.Service{
		Name:        s.Name,
		DisplayName: s.DisplayName,
		BinaryPath:  s.BinaryPath,
		StartType:   string(s.StartType),
		Account:     s.Account,
		SystemRef:   s.SystemRef,
	}
}

func encodeApplication(a *datagen.ApplicationIdentity) *environmentv1.Application {
	return &environmentv1.Application{
		Name:        a.Name,
		Version:     a.Version,
		Vendor:      a.Vendor,
		InstallPath: a.InstallPath,
		InstallDate: a.InstallDate,
		SystemRef:   a.SystemRef,
	}
}

func encodeApplianceOS(o *datagen.ApplianceOS) *environmentv1.ApplianceOs {
	return &environmentv1.ApplianceOs{Vendor: string(o.Vendor), Family: string(o.Family), Version: o.Version}
}

func (e *encoder) storageSystem(s *datagen.StorageSystemIdentity) *environmentv1.StorageSystem {
	return &environmentv1.StorageSystem{
		Vendor:              string(s.Vendor),
		Model:               s.Model,
		Serial:              s.Serial,
		Os:                  optional(s.OS, encodeApplianceOS),
		Wwn:                 s.WWN,
		Iqn:                 s.IQN,
		Wwpn:                texts(s.WWPN),
		Naa:                 s.NAA,
		Capacity:            encodeStorageCapacity(&s.Capacity),
		Controllers:         values(s.Controllers, encodeStorageController),
		Shelves:             values(s.Shelves, encodeStorageShelf),
		Drives:              values(s.Drives, encodeStorageDrive),
		AdminUsername:       e.username("storage_systems.admin_username", s.AdminUserRef),
		ManagementInterface: optional(s.ManagementInterface, encodeInterface),
		Clock:               optional(s.Clock, encodeMachineClock),
		Location:            optional(s.Location, encodeLocation),
		Hardware:            optional(s.Hardware, encodeHardware),
	}
}

func encodeStorageCapacity(c *datagen.StorageCapacity) *environmentv1.StorageCapacity {
	return &environmentv1.StorageCapacity{
		RawCapacityTb:       c.RawCapacityTB,
		UsableCapacityTb:    c.UsableCapacityTB,
		EffectiveCapacityTb: c.EffectiveCapacityTB,
		DataReductionRatio:  c.DataReductionRatio,
	}
}

func encodeStorageController(c *datagen.StorageController) *environmentv1.StorageController {
	return &environmentv1.StorageController{
		Id:              c.ID,
		Serial:          c.Serial,
		Role:            c.Role,
		FirmwareVersion: c.FirmwareVersion,
	}
}

func encodeStorageShelf(s *datagen.StorageShelf) *environmentv1.StorageShelf {
	return &environmentv1.StorageShelf{
		Id:        s.ID,
		Model:     s.Model,
		DriveBays: int64(s.DriveBays),
		Drives:    values(s.Drives, encodeStorageDrive),
	}
}

func encodeStorageDrive(d *datagen.StorageDrive) *environmentv1.StorageDrive {
	return &environmentv1.StorageDrive{
		Slot:       d.Slot,
		Type:       d.Type,
		CapacityTb: d.CapacityTB,
		Model:      d.Model,
		Serial:     d.Serial,
	}
}

func (e *encoder) networkSystem(n *datagen.NetworkSystemIdentity) *environmentv1.NetworkSystem {
	return &environmentv1.NetworkSystem{
		Hostname:            n.Hostname,
		Fqdn:                n.FQDN,
		Vendor:              string(n.Vendor),
		Model:               n.Model,
		Serial:              n.Serial,
		Os:                  optional(n.OS, encodeApplianceOS),
		Interfaces:          values(n.Interfaces, encodeInterface),
		ManagementInterface: optional(n.ManagementInterface, encodeInterface),
		L2Switching:         optional(n.L2Switching, encodeL2Switching),
		L3Routing:           optional(n.L3Routing, encodeL3Routing),
		Firewall:            optional(n.Firewall, encodeFirewall),
		LoadBalancing:       optional(n.LoadBalancing, encodeLoadBalancing),
		Wireless:            optional(n.Wireless, encodeWireless),
		AdminUsername:       e.username("network_systems.admin_username", n.AdminUserRef),
		VpnTermination:      optional(n.VPNTermination, encodeVPNTermination),
		WanOptimization:     optional(n.WANOptimization, encodeWANOptimization),
		Proxy:               optional(n.Proxy, encodeProxy),
		Dpi:                 optional(n.DPI, encodeDPI),
		Clock:               optional(n.Clock, encodeMachineClock),
		Location:            optional(n.Location, encodeLocation),
		Hardware:            optional(n.Hardware, encodeHardware),
	}
}

func encodeL2Switching(l *datagen.L2SwitchingCapability) *environmentv1.L2Switching {
	return &environmentv1.L2Switching{
		VlanCount:    int64(l.VLANCount),
		MacTableSize: int64(l.MACTableSize),
		StpMode:      l.STPMode,
	}
}

func encodeL3Routing(l *datagen.L3RoutingCapability) *environmentv1.L3Routing {
	return &environmentv1.L3Routing{
		Protocols:   texts(l.Protocols),
		FibSize:     int64(l.FIBSize),
		BgpEnabled:  l.BGPEnabled,
		OspfEnabled: l.OSPFEnabled,
	}
}

func encodeFirewall(f *datagen.FirewallCapability) *environmentv1.Firewall {
	return &environmentv1.Firewall{
		RuleCount:          int64(f.RuleCount),
		Nat:                f.NAT,
		VpnTermination:     f.VPNTermination,
		StatefulInspection: f.StatefulInspection,
	}
}

func encodeLoadBalancing(l *datagen.LoadBalancingCapability) *environmentv1.LoadBalancing {
	return &environmentv1.LoadBalancing{
		VirtualServers: int64(l.VirtualServers),
		PoolMembers:    int64(l.PoolMembers),
		Persistence:    l.Persistence,
		SslOffload:     l.SSLOffload,
	}
}

func encodeWireless(w *datagen.WirelessCapability) *environmentv1.Wireless {
	return &environmentv1.Wireless{
		RadioCount:     int64(w.RadioCount),
		ControllerMode: w.ControllerMode,
		MaxAps:         int64(w.MaxAPs),
	}
}

func encodeVPNTermination(v *datagen.VPNTerminationCapability) *environmentv1.VpnTermination {
	return &environmentv1.VpnTermination{
		Protocols:         texts(v.Protocols),
		SiteToSiteTunnels: int64(v.SiteToSiteTunnels),
		RemoteAccessUsers: int64(v.RemoteAccessUsers),
	}
}

func encodeWANOptimization(w *datagen.WANOptimizationCapability) *environmentv1.WanOptimization {
	return &environmentv1.WanOptimization{
		Compression:   w.Compression,
		Deduplication: w.Deduplication,
	}
}

func encodeProxy(p *datagen.ProxyCapability) *environmentv1.Proxy {
	return &environmentv1.Proxy{Forward: p.Forward, Reverse: p.Reverse}
}

func encodeDPI(d *datagen.DPICapability) *environmentv1.Dpi {
	return &environmentv1.Dpi{Engine: d.Engine}
}

func encodeObjectStore(v *datagen.ObjectStoreIdentity) *environmentv1.ObjectStore {
	return &environmentv1.ObjectStore{
		Hostname:            v.Hostname,
		Fqdn:                v.FQDN,
		Vendor:              string(v.Vendor),
		Model:               v.Model,
		Os:                  optional(v.OS, encodeApplianceOS),
		S3Endpoint:          v.S3Endpoint,
		Buckets:             int64(v.Buckets),
		Capacity:            encodeStorageCapacity(&v.Capacity),
		Nodes:               values(v.Nodes, encodeObjectStoreNode),
		ManagementInterface: optional(v.ManagementInterface, encodeInterface),
		Clock:               optional(v.Clock, encodeMachineClock),
		Location:            optional(v.Location, encodeLocation),
	}
}

func encodeObjectStoreNode(v *datagen.ObjectStoreNode) *environmentv1.ObjectStoreNode {
	return &environmentv1.ObjectStoreNode{
		Name:     v.Name,
		Drives:   int64(v.Drives),
		Location: optional(v.Location, encodeLocation),
		Hardware: optional(v.Hardware, encodeHardware),
	}
}

func encodeBackupAppliance(v *datagen.BackupApplianceIdentity) *environmentv1.BackupAppliance {
	return &environmentv1.BackupAppliance{
		Hostname:            v.Hostname,
		Fqdn:                v.FQDN,
		Vendor:              string(v.Vendor),
		Model:               v.Model,
		Serial:              v.Serial,
		Os:                  optional(v.OS, encodeApplianceOS),
		Protocols:           texts(v.Protocols),
		Capacity:            encodeStorageCapacity(&v.Capacity),
		ManagementInterface: optional(v.ManagementInterface, encodeInterface),
		Clock:               optional(v.Clock, encodeMachineClock),
		Location:            optional(v.Location, encodeLocation),
		Hardware:            optional(v.Hardware, encodeHardware),
	}
}

func encodeHCINode(v *datagen.HCINodeIdentity) *environmentv1.HciNode {
	return &environmentv1.HciNode{
		Hostname:            v.Hostname,
		Fqdn:                v.FQDN,
		Vendor:              string(v.Vendor),
		Model:               v.Model,
		Serial:              v.Serial,
		ClusterName:         v.ClusterName,
		MaxClusterNodes:     int64(v.MaxClusterNodes),
		MaxFailedNodes:      optionalInt(v.MaxFailedNodes),
		Os:                  optional(v.OS, encodeApplianceOS),
		Hypervisor:          encodeOSInfo(&v.Hypervisor),
		CpuCores:            int64(v.CPUCores),
		MemoryGb:            int64(v.MemoryGB),
		Drives:              values(v.Drives, encodeStorageDrive),
		ManagementInterface: optional(v.ManagementInterface, encodeInterface),
		Clock:               optional(v.Clock, encodeMachineClock),
		Location:            optional(v.Location, encodeLocation),
		Hardware:            optional(v.Hardware, encodeHardware),
	}
}

func encodeMainframe(v *datagen.MainframeIdentity) *environmentv1.Mainframe {
	return &environmentv1.Mainframe{
		Hostname:            v.Hostname,
		Fqdn:                v.FQDN,
		Vendor:              string(v.Vendor),
		MachineType:         v.MachineType,
		Model:               v.Model,
		CapacityModel:       v.CapacityModel,
		Serial:              v.Serial,
		Cps:                 int64(v.CPs),
		Ziips:               int64(v.ZIIPs),
		Ifls:                int64(v.IFLs),
		MemoryGb:            int64(v.MemoryGB),
		Sysplex:             v.Sysplex,
		Lpars:               values(v.LPARs, encodeLPAR),
		ManagementInterface: optional(v.ManagementInterface, encodeInterface),
		Clock:               optional(v.Clock, encodeMachineClock),
		Location:            optional(v.Location, encodeLocation),
		Hardware:            optional(v.Hardware, encodeHardware),
	}
}

func encodeLPAR(v *datagen.LPARIdentity) *environmentv1.Lpar {
	return &environmentv1.Lpar{
		Name:              v.Name,
		Os:                optional(v.OS, encodeApplianceOS),
		LogicalProcessors: int64(v.LogicalProcessors),
		MemoryGb:          int64(v.MemoryGB),
	}
}

func encodeEdgeGateway(v *datagen.EdgeGatewayIdentity) *environmentv1.EdgeGateway {
	return &environmentv1.EdgeGateway{
		Hostname:            v.Hostname,
		Fqdn:                v.FQDN,
		Vendor:              string(v.Vendor),
		Model:               v.Model,
		Serial:              v.Serial,
		Os:                  optional(v.OS, encodeApplianceOS),
		Protocols:           texts(v.Protocols),
		Uplink:              v.Uplink,
		ManagementInterface: optional(v.ManagementInterface, encodeInterface),
		Clock:               optional(v.Clock, encodeMachineClock),
		Location:            optional(v.Location, encodeLocation),
		Hardware:            optional(v.Hardware, encodeHardware),
	}
}

func encodeLocation(l *datagen.PhysicalLocation) *environmentv1.PhysicalLocation {
	return &environmentv1.PhysicalLocation{
		Site:       l.Site,
		Datacenter: l.Datacenter,
		Room:       l.Room,
		Row:        l.Row,
		Rack:       l.Rack,
		Unit:       int64(l.Unit),
		Units:      int64(l.Units),
	}
}

func encodeHardware(h *datagen.Hardware) *environmentv1.Hardware {
	return &environmentv1.Hardware{
		Vendor:               h.Vendor,
		Model:                h.Model,
		ManagementController: h.ManagementController,
		SuppliesNeeded:       int64(h.SuppliesNeeded),
		MinWatts:             h.MinWatts,
		MaxWatts:             h.MaxWatts,
		InletMinCelsius:      int64(h.InletMinCelsius),
		InletMaxCelsius:      int64(h.InletMaxCelsius),
		Components:           values(h.Components, encodeComponent),
	}
}

func encodeComponent(v *datagen.Component) *environmentv1.Component {
	return &environmentv1.Component{
		Id:        v.ID,
		Type:      string(v.Type),
		Name:      v.Name,
		Parent:    v.Parent,
		Model:     v.Model,
		Feed:      v.Feed,
		Watts:     int64(v.Watts),
		Bytes:     v.Bytes,
		Volts:     int64(v.Volts),
		RaidLevel: v.RAIDLevel,
	}
}

func (e *encoder) site(s *datagen.Site) *environmentv1.Site {
	return &environmentv1.Site{
		Name:        s.Name,
		Datacenters: pointers(&e.converter, "datacenters", s.Datacenters, e.datacenter),
		Rooms:       pointers(&e.converter, "rooms", s.Rooms, e.room),
	}
}

func (e *encoder) datacenter(d *datagen.Datacenter) *environmentv1.Datacenter {
	return &environmentv1.Datacenter{Name: d.Name, Rooms: pointers(&e.converter, "rooms", d.Rooms, e.room)}
}

func (e *encoder) room(r *datagen.Room) *environmentv1.Room {
	return &environmentv1.Room{Name: r.Name, Rows: pointers(&e.converter, "rows", r.Rows, e.row)}
}

func (e *encoder) row(r *datagen.Row) *environmentv1.Row {
	return &environmentv1.Row{Name: r.Name, Racks: pointers(&e.converter, "racks", r.Racks, encodeRack)}
}

func encodeRack(r *datagen.Rack) *environmentv1.Rack {
	return &environmentv1.Rack{Name: r.Name, Units: int64(r.Units), PowerFeeds: texts(r.PowerFeeds)}
}

func (e *encoder) directory(d *datagen.Directory) *environmentv1.Directory {
	c := &e.converter
	return &environmentv1.Directory{
		OrganizationalUnits: pointers(c, "organizational_units", d.OrganizationalUnits, encodeOrganizationalUnit),
		DomainControllers:   pointers(c, "domain_controllers", d.DomainControllers, encodeDomainController),
		ComputerAccounts:    pointers(c, "computer_accounts", d.ComputerAccounts, encodeComputerAccount),
		CaHost:              d.CAHost,
	}
}

func encodeOrganizationalUnit(o *datagen.OrganizationalUnit) *environmentv1.OrganizationalUnit {
	return &environmentv1.OrganizationalUnit{Name: o.Name, Dn: o.DN}
}

func encodeDomainController(d *datagen.DomainController) *environmentv1.DomainController {
	return &environmentv1.DomainController{
		Hostname:      d.Hostname,
		Site:          d.Site,
		GlobalCatalog: d.GlobalCatalog,
		FsmoRoles:     values(d.FSMORoles, func(r *datagen.FSMORole) string { return string(*r) }),
		DsaGuid:       d.DSAGUID,
	}
}

func encodeComputerAccount(a *datagen.ComputerAccount) *environmentv1.ComputerAccount {
	return &environmentv1.ComputerAccount{
		Hostname:              a.Hostname,
		SamAccountName:        a.SAMAccountName,
		Sid:                   a.SID,
		Dn:                    a.DN,
		UserAccountControl:    int64(a.UserAccountControl),
		PrimaryGroupId:        int64(a.PrimaryGroupID),
		ServicePrincipalNames: texts(a.ServicePrincipalNames),
	}
}

func encodeServiceAccount(a *datagen.ServiceAccount) *environmentv1.ServiceAccount {
	return &environmentv1.ServiceAccount{
		Name:                  a.Name,
		Kind:                  string(a.Kind),
		Hosts:                 texts(a.Hosts),
		Services:              texts(a.Services),
		Applications:          texts(a.Applications),
		Owner:                 a.Owner,
		Sid:                   a.SID,
		Dn:                    a.DN,
		UserAccountControl:    int64(a.UserAccountControl),
		ServicePrincipalNames: texts(a.ServicePrincipalNames),
		ObjectStore:           a.ObjectStore,
	}
}

func (e *encoder) credential(c *datagen.Credential) *environmentv1.Credential {
	return &environmentv1.Credential{
		Id:      c.ID,
		Kind:    string(c.Kind),
		Account: c.Account,
		SetAt:   e.timestamp("credentials.set_at", c.SetAt),
		DueAt:   e.timestamp("credentials.due_at", c.DueAt),
	}
}

func (e *encoder) serverCertificate(c *datagen.ServerCertificate) *environmentv1.ServerCertificate {
	return &environmentv1.ServerCertificate{
		MachineId:   c.MachineID,
		Service:     c.Service,
		Application: c.Application,
		Template:    c.Template,
		Owner:       c.Owner,
		Cert:        e.certificate(&c.Cert),
	}
}

func encodeAccessRole(r *datagen.AccessRole) *environmentv1.AccessRole {
	return &environmentv1.AccessRole{ObjectStore: r.ObjectStore, Name: r.Name, Members: texts(r.Members)}
}

func encodeAccessPolicy(p *datagen.AccessPolicy) *environmentv1.AccessPolicy {
	return &environmentv1.AccessPolicy{ObjectStore: p.ObjectStore, Vault: p.Vault, Grants: values(p.Grants, encodeAccessGrant)}
}

func encodeAccessGrant(g *datagen.AccessGrant) *environmentv1.AccessGrant {
	return &environmentv1.AccessGrant{Account: g.Account, Permission: string(g.Permission)}
}

func encodeRelationship(r *datagen.Relationship) *environmentv1.Relationship {
	return &environmentv1.Relationship{
		Type:           string(r.Type),
		From:           encodeEndpoint(r.From),
		To:             encodeEndpoint(r.To),
		Requirement:    r.Requirement,
		Needed:         int64(r.Needed),
		Effect:         string(r.Effect),
		Standby:        r.Standby,
		Protocol:       r.Protocol,
		Transport:      r.Transport,
		Port:           int64(r.Port),
		OpenedByTarget: r.OpenedByTarget,
	}
}

func encodeUserProgram(p *datagen.UserProgram) *environmentv1.UserProgram {
	return &environmentv1.UserProgram{Runtime: p.Runtime, Name: p.Name, Version: p.Version}
}

func (e *encoder) changeEvent(c *datagen.ChangeEvent) *environmentv1.ChangeEvent {
	return &environmentv1.ChangeEvent{
		Time:       e.timestamp("change_events.time", c.Time),
		Kind:       string(c.Kind),
		Target:     encodeEndpoint(c.Target),
		Subject:    c.Subject,
		From:       c.From,
		To:         c.To,
		Os:         optional(c.OS, encodeOSInfo),
		Outage:     int64(c.Outage),
		Lasts:      int64(c.Lasts),
		Rate:       c.Rate,
		ErrorShare: c.ErrorShare,
		Latency:    c.Latency,
		Peers:      values(c.Peers, func(p *datagen.Endpoint) *environmentv1.RelationshipEndpoint { return encodeEndpoint(*p) }),
		PeerRate:   c.PeerRate,
	}
}

func (e *encoder) failure(f *datagen.Failure) *environmentv1.Failure {
	return &environmentv1.Failure{
		Id:         f.ID,
		Time:       e.timestamp("failures.time", f.Time),
		Kind:       string(f.Kind),
		Subject:    f.Subject,
		Targets:    values(f.Targets, func(t *datagen.Endpoint) *environmentv1.RelationshipEndpoint { return encodeEndpoint(*t) }),
		State:      string(f.State),
		Lead:       int64(f.Lead),
		Lasts:      int64(f.Lasts),
		ErrorShare: f.ErrorShare,
		Latency:    f.Latency,
		Rate:       f.Rate,
		Failover:   int64(f.Failover),
		Component:  f.Component,
		Feeds:      texts(f.Feeds),
	}
}

func (e *encoder) traffic(t *datagen.Traffic) *environmentv1.Traffic {
	return &environmentv1.Traffic{Start: e.timestamp("traffic.start", t.Start), Seed: t.Seed}
}

func encodePartition(p *datagen.Partition) *environmentv1.Partition {
	return &environmentv1.Partition{Instance: p.Instance, MachineIds: texts(p.MachineIDs)}
}

func encodeEndpoint(e datagen.Endpoint) *environmentv1.RelationshipEndpoint {
	return &environmentv1.RelationshipEndpoint{MachineId: e.MachineID, Software: e.Software}
}

// optionalInt tells an absent value from 0.
func optionalInt(v *int) *int64 {
	if v == nil {
		return nil
	}
	i := int64(*v)
	return &i
}
