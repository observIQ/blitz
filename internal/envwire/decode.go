package envwire

import (
	"bytes"
	"cmp"
	"fmt"
	"time"

	"github.com/observiq/blitz/internal/datagen"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	"google.golang.org/protobuf/types/known/anypb"
)

type decoder struct {
	converter
	users map[string]*datagen.UserIdentity
}

func (d *decoder) int(name string, v int64) int { return intFrom[int](&d.converter, name, v) }

// optionalInt tells an absent value from 0.
func (d *decoder) optionalInt(name string, v *int64) *int {
	if v == nil {
		return nil
	}
	i := d.int(name, *v)
	return &i
}

// user resolves a wire reference to one of the environment's users.
func (d *decoder) user(name, username string) *datagen.UserIdentity {
	if username == "" {
		return nil
	}
	u := d.users[username]
	if u == nil {
		d.fail(fmt.Errorf("%s: %q does not name a user in this environment", name, username))
	}
	return u
}

func (d *decoder) environment(pb *environmentv1.Environment) *datagen.Environment {
	c := &d.converter
	users := pointers(c, "users", pb.GetUsers(), decodeUser)
	d.users = usersByName(users) // before the machines, which refer to users
	return &datagen.Environment{
		Domain:         optional(pb.GetDomain(), d.domain),
		Networks:       pointers(c, "networks", pb.GetNetworks(), d.network),
		Users:          users,
		Groups:         pointers(c, "groups", pb.GetGroups(), decodeGroup),
		Systems:        pointers(c, "systems", pb.GetSystems(), d.system),
		StorageSystems: pointers(c, "storage_systems", pb.GetStorageSystems(), d.storageSystem),
		NetworkSystems: pointers(c, "network_systems", pb.GetNetworkSystems(), d.networkSystem),

		ObjectStores:     pointers(c, "object_stores", pb.GetObjectStores(), d.objectStore),
		BackupAppliances: pointers(c, "backup_appliances", pb.GetBackupAppliances(), d.backupAppliance),
		HCINodes:         pointers(c, "hci_nodes", pb.GetHciNodes(), d.hciNode),
		Mainframes:       pointers(c, "mainframes", pb.GetMainframes(), d.mainframe),
		EdgeGateways:     pointers(c, "edge_gateways", pb.GetEdgeGateways(), d.edgeGateway),

		Sites:       pointers(c, "sites", pb.GetSites(), d.site),
		TimeServers: pointers(c, "time_servers", pb.GetTimeServers(), d.timeServer),
		Start:       d.time("start", pb.GetStart()),

		Directory:       optional(pb.GetDirectory(), d.directory),
		ServiceAccounts: pointers(c, "service_accounts", pb.GetServiceAccounts(), d.serviceAccount),
		Credentials:     pointers(c, "credentials", pb.GetCredentials(), d.credential),
		Certificates:    pointers(c, "certificates", pb.GetCertificates(), d.serverCertificate),
		AccessRoles:     pointers(c, "access_roles", pb.GetAccessRoles(), decodeAccessRole),
		AccessPolicies:  pointers(c, "access_policies", pb.GetAccessPolicies(), d.accessPolicy),
		DNSSuffix:       pb.GetDnsSuffix(),

		Relationships: pointers(c, "relationships", pb.GetRelationships(), d.relationship),

		ChangeEvents: pointers(c, "change_events", pb.GetChangeEvents(), d.changeEvent),
		UserPrograms: pointers(c, "user_programs", pb.GetUserPrograms(), decodeUserProgram),
		Failures:     pointers(c, "failures", pb.GetFailures(), d.failure),
		Partitions:   pointers(c, "partitions", pb.GetPartitions(), decodePartition),
		Traffic:      optional(pb.GetTraffic(), d.traffic),

		ExtraIdentities: pointers(c, "extra_identities", pb.GetExtraIdentities(), decodeExtraIdentity),
	}
}

func decodeExtraIdentity(pb *anypb.Any) *datagen.ExtraIdentity {
	return &datagen.ExtraIdentity{TypeURL: pb.GetTypeUrl(), Value: bytes.Clone(pb.GetValue())}
}

func (d *decoder) domain(pb *environmentv1.Domain) *datagen.DomainIdentity {
	return &datagen.DomainIdentity{
		Name:            pb.GetName(),
		NetBIOSName:     pb.GetNetbiosName(),
		ForestName:      pb.GetForestName(),
		DomainSID:       pb.GetDomainSid(),
		FunctionalLevel: pb.GetFunctionalLevel(),
		Sites:           texts(pb.GetSites()),
		CA:              optional(pb.GetCa(), d.certAuthority),
		// A Blitz that does not send the type knows only this one.
		Type: datagen.DomainType(cmp.Or(pb.GetType(), string(datagen.DomainWindows))),
	}
}

func (d *decoder) certAuthority(pb *environmentv1.CertAuthority) *datagen.CertAuthority {
	return &datagen.CertAuthority{
		CommonName:   pb.GetCommonName(),
		Thumbprint:   pb.GetThumbprint(),
		SerialNumber: pb.GetSerialNumber(),
		ValidFrom:    d.time("ca.valid_from", pb.GetValidFrom()),
		ValidTo:      d.time("ca.valid_to", pb.GetValidTo()),
		CRLDistPoint: pb.GetCrlDistPoint(),
	}
}

func (d *decoder) network(pb *environmentv1.Network) *datagen.NetworkIdentity {
	return &datagen.NetworkIdentity{
		ID:          pb.GetId(),
		Name:        pb.GetName(),
		CIDR:        pb.GetCidr(),
		IPv6CIDR:    pb.GetIpv6Cidr(),
		Gateway:     pb.GetGateway(),
		VLAN:        d.int("networks.vlan", pb.GetVlan()),
		DNSServers:  texts(pb.GetDnsServers()),
		DHCPEnabled: pb.GetDhcpEnabled(),
		Zone:        pb.GetZone(),
	}
}

func decodeUser(pb *environmentv1.User) *datagen.UserIdentity {
	return &datagen.UserIdentity{
		FirstName:   pb.GetFirstName(),
		LastName:    pb.GetLastName(),
		Username:    pb.GetUsername(),
		UPN:         pb.GetUpn(),
		DisplayName: pb.GetDisplayName(),
		Email:       pb.GetEmail(),
		SID:         pb.GetSid(),
		Department:  pb.GetDepartment(),
		Title:       pb.GetTitle(),
		DN:          pb.GetDn(),
		GroupSIDs:   texts(pb.GetGroupSids()),
	}
}

func decodeGroup(pb *environmentv1.Group) *datagen.GroupIdentity {
	return &datagen.GroupIdentity{
		Name:        pb.GetName(),
		SID:         pb.GetSid(),
		DN:          pb.GetDn(),
		Scope:       datagen.GroupScope(pb.GetScope()),
		Type:        datagen.GroupType(pb.GetType()),
		MemberSIDs:  texts(pb.GetMemberSids()),
		Description: pb.GetDescription(),
	}
}

func (d *decoder) system(pb *environmentv1.System) *datagen.SystemIdentity {
	c := &d.converter
	return &datagen.SystemIdentity{
		Hostname:     pb.GetHostname(),
		FQDN:         pb.GetFqdn(),
		OSInfo:       decodeOSInfo(pb.GetOsInfo()),
		HostID:       pb.GetHostId(),
		Arch:         datagen.Arch(pb.GetArch()),
		Role:         datagen.SystemRole(pb.GetRole()),
		Tier:         datagen.DeploymentTier(pb.GetTier()),
		Domain:       pb.GetDomain(),
		OUPath:       pb.GetOuPath(),
		CPUCores:     d.int("systems.cpu_cores", pb.GetCpuCores()),
		MemoryMB:     d.int("systems.memory_mb", pb.GetMemoryMb()),
		DiskGB:       d.int("systems.disk_gb", pb.GetDiskGb()),
		Interfaces:   pointers(c, "interfaces", pb.GetInterfaces(), value(d.networkInterface)),
		Cert:         optional(pb.GetCert(), d.certificate),
		Image:        optional(pb.GetImage(), decodeHostImage),
		Services:     pointers(c, "services", pb.GetServices(), decodeService),
		Applications: pointers(c, "applications", pb.GetApplications(), decodeApplication),
		BuiltForApps: pb.GetBuiltForApps(),
		Clock:        optional(pb.GetClock(), d.machineClock),
		Location:     optional(pb.GetLocation(), d.location),
		Hardware:     optional(pb.GetHardware(), d.hardware),
	}
}

func (d *decoder) timeServer(pb *environmentv1.TimeServer) *datagen.TimeServer {
	return &datagen.TimeServer{Hostname: pb.GetHostname(), Clock: optional(pb.GetClock(), d.machineClock)}
}

func (d *decoder) machineClock(pb *environmentv1.MachineClock) *datagen.MachineClock {
	return &datagen.MachineClock{
		Upstream:     pb.GetUpstream(),
		Stratum:      d.int("clock.stratum", pb.GetStratum()),
		PollSeconds:  d.int("clock.poll_seconds", pb.GetPollSeconds()),
		OffsetMicros: d.int("clock.offset_micros", pb.GetOffsetMicros()),
		JitterMicros: d.int("clock.jitter_micros", pb.GetJitterMicros()),
		DriftPPB:     d.int("clock.drift_ppb", pb.GetDriftPpb()),
		StepMicros:   d.int("clock.step_micros", pb.GetStepMicros()),
		Seed:         pb.GetSeed(),
	}
}

func decodeOSInfo(pb *environmentv1.OsInfo) datagen.OSInfo {
	return datagen.OSInfo{
		Type:        datagen.OSType(pb.GetType()),
		Name:        pb.GetName(),
		Version:     pb.GetVersion(),
		BuildID:     pb.GetBuildId(),
		Description: pb.GetDescription(),
	}
}

func (d *decoder) networkInterface(pb *environmentv1.NetworkInterface) *datagen.NetworkInterface {
	return &datagen.NetworkInterface{
		Name:       pb.GetName(),
		IPv4:       pb.GetIpv4(),
		IPv6:       pb.GetIpv6(),
		MACAddress: pb.GetMacAddress(),
		SubnetID:   pb.GetSubnetId(),
		VLAN:       d.int("interfaces.vlan", pb.GetVlan()),
	}
}

func (d *decoder) certificate(pb *environmentv1.Certificate) *datagen.CertInfo {
	return &datagen.CertInfo{
		SubjectCN:    pb.GetSubjectCn(),
		Issuer:       pb.GetIssuer(),
		SerialNumber: pb.GetSerialNumber(),
		Thumbprint:   pb.GetThumbprint(),
		ValidFrom:    d.time("cert.valid_from", pb.GetValidFrom()),
		ValidTo:      d.time("cert.valid_to", pb.GetValidTo()),
		SANs:         texts(pb.GetSans()),
	}
}

func decodeHostImage(pb *environmentv1.HostImage) *datagen.HostImage {
	return &datagen.HostImage{ID: pb.GetId(), Name: pb.GetName(), Version: pb.GetVersion()}
}

func decodeService(pb *environmentv1.Service) *datagen.ServiceIdentity {
	return &datagen.ServiceIdentity{
		Name:        pb.GetName(),
		DisplayName: pb.GetDisplayName(),
		BinaryPath:  pb.GetBinaryPath(),
		StartType:   datagen.ServiceStartType(pb.GetStartType()),
		Account:     pb.GetAccount(),
		SystemRef:   pb.GetSystemRef(),
	}
}

func decodeApplication(pb *environmentv1.Application) *datagen.ApplicationIdentity {
	return &datagen.ApplicationIdentity{
		Name:        pb.GetName(),
		Version:     pb.GetVersion(),
		Vendor:      pb.GetVendor(),
		InstallPath: pb.GetInstallPath(),
		InstallDate: pb.GetInstallDate(),
		SystemRef:   pb.GetSystemRef(),
	}
}

func decodeApplianceOS(pb *environmentv1.ApplianceOs) *datagen.ApplianceOS {
	return &datagen.ApplianceOS{
		Vendor:  datagen.ApplianceVendor(pb.GetVendor()),
		Family:  datagen.ApplianceOSFamily(pb.GetFamily()),
		Version: pb.GetVersion(),
	}
}

func (d *decoder) storageSystem(pb *environmentv1.StorageSystem) *datagen.StorageSystemIdentity {
	c := &d.converter
	return &datagen.StorageSystemIdentity{
		Vendor:              datagen.StorageVendor(pb.GetVendor()),
		Model:               pb.GetModel(),
		Serial:              pb.GetSerial(),
		OS:                  optional(pb.GetOs(), decodeApplianceOS),
		WWN:                 pb.GetWwn(),
		IQN:                 pb.GetIqn(),
		WWPN:                texts(pb.GetWwpn()),
		NAA:                 pb.GetNaa(),
		Capacity:            decodeStorageCapacity(pb.GetCapacity()),
		Controllers:         pointers(c, "controllers", pb.GetControllers(), decodeStorageController),
		Shelves:             pointers(c, "shelves", pb.GetShelves(), d.storageShelf),
		Drives:              pointers(c, "drives", pb.GetDrives(), decodeStorageDrive),
		AdminUserRef:        d.user("storage_systems.admin_username", pb.GetAdminUsername()),
		ManagementInterface: optional(pb.GetManagementInterface(), d.networkInterface),
		Clock:               optional(pb.GetClock(), d.machineClock),
		Location:            optional(pb.GetLocation(), d.location),
		Hardware:            optional(pb.GetHardware(), d.hardware),
	}
}

func decodeStorageCapacity(pb *environmentv1.StorageCapacity) datagen.StorageCapacity {
	return datagen.StorageCapacity{
		RawCapacityTB:       pb.GetRawCapacityTb(),
		UsableCapacityTB:    pb.GetUsableCapacityTb(),
		EffectiveCapacityTB: pb.GetEffectiveCapacityTb(),
		DataReductionRatio:  pb.GetDataReductionRatio(),
	}
}

func decodeStorageController(pb *environmentv1.StorageController) datagen.StorageController {
	return datagen.StorageController{
		ID:              pb.GetId(),
		Serial:          pb.GetSerial(),
		Role:            pb.GetRole(),
		FirmwareVersion: pb.GetFirmwareVersion(),
	}
}

func (d *decoder) storageShelf(pb *environmentv1.StorageShelf) datagen.StorageShelf {
	return datagen.StorageShelf{
		ID:        pb.GetId(),
		Model:     pb.GetModel(),
		DriveBays: d.int("shelves.drive_bays", pb.GetDriveBays()),
		Drives:    pointers(&d.converter, "drives", pb.GetDrives(), decodeStorageDrive),
	}
}

func decodeStorageDrive(pb *environmentv1.StorageDrive) datagen.StorageDrive {
	return datagen.StorageDrive{
		Slot:       pb.GetSlot(),
		Type:       pb.GetType(),
		CapacityTB: pb.GetCapacityTb(),
		Model:      pb.GetModel(),
		Serial:     pb.GetSerial(),
	}
}

func (d *decoder) networkSystem(pb *environmentv1.NetworkSystem) *datagen.NetworkSystemIdentity {
	return &datagen.NetworkSystemIdentity{
		Hostname:            pb.GetHostname(),
		FQDN:                pb.GetFqdn(),
		Vendor:              datagen.ApplianceVendor(pb.GetVendor()),
		Model:               pb.GetModel(),
		Serial:              pb.GetSerial(),
		OS:                  optional(pb.GetOs(), decodeApplianceOS),
		Interfaces:          pointers(&d.converter, "interfaces", pb.GetInterfaces(), value(d.networkInterface)),
		ManagementInterface: optional(pb.GetManagementInterface(), d.networkInterface),
		L2Switching:         optional(pb.GetL2Switching(), d.l2Switching),
		L3Routing:           optional(pb.GetL3Routing(), d.l3Routing),
		Firewall:            optional(pb.GetFirewall(), d.firewall),
		LoadBalancing:       optional(pb.GetLoadBalancing(), d.loadBalancing),
		Wireless:            optional(pb.GetWireless(), d.wireless),
		AdminUserRef:        d.user("network_systems.admin_username", pb.GetAdminUsername()),
		VPNTermination:      optional(pb.GetVpnTermination(), d.vpnTermination),
		WANOptimization:     optional(pb.GetWanOptimization(), decodeWANOptimization),
		Proxy:               optional(pb.GetProxy(), decodeProxy),
		DPI:                 optional(pb.GetDpi(), decodeDPI),
		Clock:               optional(pb.GetClock(), d.machineClock),
		Location:            optional(pb.GetLocation(), d.location),
		Hardware:            optional(pb.GetHardware(), d.hardware),
	}
}

func (d *decoder) l2Switching(pb *environmentv1.L2Switching) *datagen.L2SwitchingCapability {
	return &datagen.L2SwitchingCapability{
		VLANCount:    d.int("l2_switching.vlan_count", pb.GetVlanCount()),
		MACTableSize: d.int("l2_switching.mac_table_size", pb.GetMacTableSize()),
		STPMode:      pb.GetStpMode(),
	}
}

func (d *decoder) l3Routing(pb *environmentv1.L3Routing) *datagen.L3RoutingCapability {
	return &datagen.L3RoutingCapability{
		Protocols:   texts(pb.GetProtocols()),
		FIBSize:     d.int("l3_routing.fib_size", pb.GetFibSize()),
		BGPEnabled:  pb.GetBgpEnabled(),
		OSPFEnabled: pb.GetOspfEnabled(),
	}
}

func (d *decoder) firewall(pb *environmentv1.Firewall) *datagen.FirewallCapability {
	return &datagen.FirewallCapability{
		RuleCount:          d.int("firewall.rule_count", pb.GetRuleCount()),
		NAT:                pb.GetNat(),
		VPNTermination:     pb.GetVpnTermination(),
		StatefulInspection: pb.GetStatefulInspection(),
	}
}

func (d *decoder) loadBalancing(pb *environmentv1.LoadBalancing) *datagen.LoadBalancingCapability {
	return &datagen.LoadBalancingCapability{
		VirtualServers: d.int("load_balancing.virtual_servers", pb.GetVirtualServers()),
		PoolMembers:    d.int("load_balancing.pool_members", pb.GetPoolMembers()),
		Persistence:    pb.GetPersistence(),
		SSLOffload:     pb.GetSslOffload(),
	}
}

func (d *decoder) wireless(pb *environmentv1.Wireless) *datagen.WirelessCapability {
	return &datagen.WirelessCapability{
		RadioCount:     d.int("wireless.radio_count", pb.GetRadioCount()),
		ControllerMode: pb.GetControllerMode(),
		MaxAPs:         d.int("wireless.max_aps", pb.GetMaxAps()),
	}
}

func (d *decoder) vpnTermination(pb *environmentv1.VpnTermination) *datagen.VPNTerminationCapability {
	return &datagen.VPNTerminationCapability{
		Protocols:         texts(pb.GetProtocols()),
		SiteToSiteTunnels: d.int("vpn_termination.site_to_site_tunnels", pb.GetSiteToSiteTunnels()),
		RemoteAccessUsers: d.int("vpn_termination.remote_access_users", pb.GetRemoteAccessUsers()),
	}
}

func decodeWANOptimization(pb *environmentv1.WanOptimization) *datagen.WANOptimizationCapability {
	return &datagen.WANOptimizationCapability{
		Compression:   pb.GetCompression(),
		Deduplication: pb.GetDeduplication(),
	}
}

func decodeProxy(pb *environmentv1.Proxy) *datagen.ProxyCapability {
	return &datagen.ProxyCapability{Forward: pb.GetForward(), Reverse: pb.GetReverse()}
}

func decodeDPI(pb *environmentv1.Dpi) *datagen.DPICapability {
	return &datagen.DPICapability{Engine: pb.GetEngine()}
}

func (d *decoder) objectStore(pb *environmentv1.ObjectStore) *datagen.ObjectStoreIdentity {
	return &datagen.ObjectStoreIdentity{
		Hostname:            pb.GetHostname(),
		FQDN:                pb.GetFqdn(),
		Vendor:              datagen.ApplianceVendor(pb.GetVendor()),
		Model:               pb.GetModel(),
		OS:                  optional(pb.GetOs(), decodeApplianceOS),
		S3Endpoint:          pb.GetS3Endpoint(),
		Buckets:             d.int("object_stores.buckets", pb.GetBuckets()),
		Capacity:            decodeStorageCapacity(pb.GetCapacity()),
		Nodes:               pointers(&d.converter, "nodes", pb.GetNodes(), d.objectStoreNode),
		ManagementInterface: optional(pb.GetManagementInterface(), d.networkInterface),
		Clock:               optional(pb.GetClock(), d.machineClock),
		Location:            optional(pb.GetLocation(), d.location),
	}
}

func (d *decoder) objectStoreNode(pb *environmentv1.ObjectStoreNode) datagen.ObjectStoreNode {
	return datagen.ObjectStoreNode{
		Name:     pb.GetName(),
		Drives:   d.int("nodes.drives", pb.GetDrives()),
		Location: optional(pb.GetLocation(), d.location),
		Hardware: optional(pb.GetHardware(), d.hardware),
	}
}

func (d *decoder) backupAppliance(pb *environmentv1.BackupAppliance) *datagen.BackupApplianceIdentity {
	return &datagen.BackupApplianceIdentity{
		Hostname:            pb.GetHostname(),
		FQDN:                pb.GetFqdn(),
		Vendor:              datagen.ApplianceVendor(pb.GetVendor()),
		Model:               pb.GetModel(),
		Serial:              pb.GetSerial(),
		OS:                  optional(pb.GetOs(), decodeApplianceOS),
		Protocols:           texts(pb.GetProtocols()),
		Capacity:            decodeStorageCapacity(pb.GetCapacity()),
		ManagementInterface: optional(pb.GetManagementInterface(), d.networkInterface),
		Clock:               optional(pb.GetClock(), d.machineClock),
		Location:            optional(pb.GetLocation(), d.location),
		Hardware:            optional(pb.GetHardware(), d.hardware),
	}
}

func (d *decoder) hciNode(pb *environmentv1.HciNode) *datagen.HCINodeIdentity {
	return &datagen.HCINodeIdentity{
		Hostname:            pb.GetHostname(),
		FQDN:                pb.GetFqdn(),
		Vendor:              datagen.ApplianceVendor(pb.GetVendor()),
		Model:               pb.GetModel(),
		Serial:              pb.GetSerial(),
		ClusterName:         pb.GetClusterName(),
		MaxClusterNodes:     d.int("hci_nodes.max_cluster_nodes", pb.GetMaxClusterNodes()),
		MaxFailedNodes:      d.optionalInt("hci_nodes.max_failed_nodes", pb.MaxFailedNodes),
		OS:                  optional(pb.GetOs(), decodeApplianceOS),
		Hypervisor:          decodeOSInfo(pb.GetHypervisor()),
		CPUCores:            d.int("hci_nodes.cpu_cores", pb.GetCpuCores()),
		MemoryGB:            d.int("hci_nodes.memory_gb", pb.GetMemoryGb()),
		Drives:              pointers(&d.converter, "drives", pb.GetDrives(), decodeStorageDrive),
		ManagementInterface: optional(pb.GetManagementInterface(), d.networkInterface),
		Clock:               optional(pb.GetClock(), d.machineClock),
		Location:            optional(pb.GetLocation(), d.location),
		Hardware:            optional(pb.GetHardware(), d.hardware),
	}
}

func (d *decoder) mainframe(pb *environmentv1.Mainframe) *datagen.MainframeIdentity {
	return &datagen.MainframeIdentity{
		Hostname:            pb.GetHostname(),
		FQDN:                pb.GetFqdn(),
		Vendor:              datagen.ApplianceVendor(pb.GetVendor()),
		MachineType:         pb.GetMachineType(),
		Model:               pb.GetModel(),
		CapacityModel:       pb.GetCapacityModel(),
		Serial:              pb.GetSerial(),
		CPs:                 d.int("mainframes.cps", pb.GetCps()),
		ZIIPs:               d.int("mainframes.ziips", pb.GetZiips()),
		IFLs:                d.int("mainframes.ifls", pb.GetIfls()),
		MemoryGB:            d.int("mainframes.memory_gb", pb.GetMemoryGb()),
		Sysplex:             pb.GetSysplex(),
		LPARs:               pointers(&d.converter, "lpars", pb.GetLpars(), d.lpar),
		ManagementInterface: optional(pb.GetManagementInterface(), d.networkInterface),
		Clock:               optional(pb.GetClock(), d.machineClock),
		Location:            optional(pb.GetLocation(), d.location),
		Hardware:            optional(pb.GetHardware(), d.hardware),
	}
}

func (d *decoder) lpar(pb *environmentv1.Lpar) datagen.LPARIdentity {
	return datagen.LPARIdentity{
		Name:              pb.GetName(),
		OS:                optional(pb.GetOs(), decodeApplianceOS),
		LogicalProcessors: d.int("lpars.logical_processors", pb.GetLogicalProcessors()),
		MemoryGB:          d.int("lpars.memory_gb", pb.GetMemoryGb()),
	}
}

func (d *decoder) edgeGateway(pb *environmentv1.EdgeGateway) *datagen.EdgeGatewayIdentity {
	return &datagen.EdgeGatewayIdentity{
		Hostname:            pb.GetHostname(),
		FQDN:                pb.GetFqdn(),
		Vendor:              datagen.ApplianceVendor(pb.GetVendor()),
		Model:               pb.GetModel(),
		Serial:              pb.GetSerial(),
		OS:                  optional(pb.GetOs(), decodeApplianceOS),
		Protocols:           texts(pb.GetProtocols()),
		Uplink:              pb.GetUplink(),
		ManagementInterface: optional(pb.GetManagementInterface(), d.networkInterface),
		Clock:               optional(pb.GetClock(), d.machineClock),
		Location:            optional(pb.GetLocation(), d.location),
		Hardware:            optional(pb.GetHardware(), d.hardware),
	}
}

func (d *decoder) location(pb *environmentv1.PhysicalLocation) *datagen.PhysicalLocation {
	return &datagen.PhysicalLocation{
		Site:       pb.GetSite(),
		Datacenter: pb.GetDatacenter(),
		Room:       pb.GetRoom(),
		Row:        pb.GetRow(),
		Rack:       pb.GetRack(),
		Unit:       d.int("location.unit", pb.GetUnit()),
		Units:      d.int("location.units", pb.GetUnits()),
	}
}

func (d *decoder) hardware(pb *environmentv1.Hardware) *datagen.Hardware {
	return &datagen.Hardware{
		Vendor:               pb.GetVendor(),
		Model:                pb.GetModel(),
		ManagementController: pb.GetManagementController(),
		SuppliesNeeded:       d.int("hardware.supplies_needed", pb.GetSuppliesNeeded()),
		MinWatts:             pb.GetMinWatts(),
		MaxWatts:             pb.GetMaxWatts(),
		InletMinCelsius:      d.int("hardware.inlet_min_celsius", pb.GetInletMinCelsius()),
		InletMaxCelsius:      d.int("hardware.inlet_max_celsius", pb.GetInletMaxCelsius()),
		Components:           pointers(&d.converter, "hardware.components", pb.GetComponents(), d.component),
	}
}

func (d *decoder) component(pb *environmentv1.Component) datagen.Component {
	return datagen.Component{
		ID:        pb.GetId(),
		Type:      datagen.ComponentType(pb.GetType()),
		Name:      pb.GetName(),
		Parent:    pb.GetParent(),
		Model:     pb.GetModel(),
		Feed:      pb.GetFeed(),
		Watts:     d.int("component.watts", pb.GetWatts()),
		Bytes:     pb.GetBytes(),
		Volts:     d.int("component.volts", pb.GetVolts()),
		RAIDLevel: pb.GetRaidLevel(),
	}
}

func (d *decoder) site(pb *environmentv1.Site) *datagen.Site {
	return &datagen.Site{
		Name:        pb.GetName(),
		Datacenters: pointers(&d.converter, "datacenters", pb.GetDatacenters(), d.datacenter),
		Rooms:       pointers(&d.converter, "rooms", pb.GetRooms(), d.room),
	}
}

func (d *decoder) datacenter(pb *environmentv1.Datacenter) *datagen.Datacenter {
	return &datagen.Datacenter{Name: pb.GetName(), Rooms: pointers(&d.converter, "rooms", pb.GetRooms(), d.room)}
}

func (d *decoder) room(pb *environmentv1.Room) *datagen.Room {
	return &datagen.Room{Name: pb.GetName(), Rows: pointers(&d.converter, "rows", pb.GetRows(), d.row)}
}

func (d *decoder) row(pb *environmentv1.Row) *datagen.Row {
	return &datagen.Row{Name: pb.GetName(), Racks: pointers(&d.converter, "racks", pb.GetRacks(), d.rack)}
}

func (d *decoder) rack(pb *environmentv1.Rack) *datagen.Rack {
	return &datagen.Rack{Name: pb.GetName(), Units: d.int("racks.units", pb.GetUnits()), PowerFeeds: texts(pb.GetPowerFeeds())}
}

func (d *decoder) directory(pb *environmentv1.Directory) *datagen.Directory {
	c := &d.converter
	return &datagen.Directory{
		OrganizationalUnits: pointers(c, "organizational_units", pb.GetOrganizationalUnits(), decodeOrganizationalUnit),
		DomainControllers:   pointers(c, "domain_controllers", pb.GetDomainControllers(), decodeDomainController),
		ComputerAccounts:    pointers(c, "computer_accounts", pb.GetComputerAccounts(), d.computerAccount),
		CAHost:              pb.GetCaHost(),
	}
}

func decodeOrganizationalUnit(pb *environmentv1.OrganizationalUnit) *datagen.OrganizationalUnit {
	return &datagen.OrganizationalUnit{Name: pb.GetName(), DN: pb.GetDn()}
}

func decodeDomainController(pb *environmentv1.DomainController) *datagen.DomainController {
	return &datagen.DomainController{
		Hostname:      pb.GetHostname(),
		Site:          pb.GetSite(),
		GlobalCatalog: pb.GetGlobalCatalog(),
		FSMORoles:     values(pb.GetFsmoRoles(), func(r *string) datagen.FSMORole { return datagen.FSMORole(*r) }),
		DSAGUID:       pb.GetDsaGuid(),
	}
}

func (d *decoder) computerAccount(pb *environmentv1.ComputerAccount) *datagen.ComputerAccount {
	return &datagen.ComputerAccount{
		Hostname:              pb.GetHostname(),
		SAMAccountName:        pb.GetSamAccountName(),
		SID:                   pb.GetSid(),
		DN:                    pb.GetDn(),
		UserAccountControl:    d.int("computer_accounts.user_account_control", pb.GetUserAccountControl()),
		PrimaryGroupID:        d.int("computer_accounts.primary_group_id", pb.GetPrimaryGroupId()),
		ServicePrincipalNames: texts(pb.GetServicePrincipalNames()),
	}
}

func (d *decoder) serviceAccount(pb *environmentv1.ServiceAccount) *datagen.ServiceAccount {
	return &datagen.ServiceAccount{
		Name:                  pb.GetName(),
		Kind:                  datagen.ServiceAccountKind(pb.GetKind()),
		Hosts:                 texts(pb.GetHosts()),
		Services:              texts(pb.GetServices()),
		Applications:          texts(pb.GetApplications()),
		Owner:                 pb.GetOwner(),
		SID:                   pb.GetSid(),
		DN:                    pb.GetDn(),
		UserAccountControl:    d.int("service_accounts.user_account_control", pb.GetUserAccountControl()),
		ServicePrincipalNames: texts(pb.GetServicePrincipalNames()),
		ObjectStore:           pb.GetObjectStore(),
	}
}

func (d *decoder) credential(pb *environmentv1.Credential) *datagen.Credential {
	return &datagen.Credential{
		ID:      pb.GetId(),
		Kind:    datagen.CredentialKind(pb.GetKind()),
		Account: pb.GetAccount(),
		SetAt:   d.time("credentials.set_at", pb.GetSetAt()),
		DueAt:   d.time("credentials.due_at", pb.GetDueAt()),
	}
}

func (d *decoder) serverCertificate(pb *environmentv1.ServerCertificate) *datagen.ServerCertificate {
	return &datagen.ServerCertificate{
		MachineID:   pb.GetMachineId(),
		Service:     pb.GetService(),
		Application: pb.GetApplication(),
		Template:    pb.GetTemplate(),
		Owner:       pb.GetOwner(),
		Cert:        *d.certificate(pb.GetCert()),
	}
}

func decodeAccessRole(pb *environmentv1.AccessRole) *datagen.AccessRole {
	return &datagen.AccessRole{ObjectStore: pb.GetObjectStore(), Name: pb.GetName(), Members: texts(pb.GetMembers())}
}

func (d *decoder) accessPolicy(pb *environmentv1.AccessPolicy) *datagen.AccessPolicy {
	return &datagen.AccessPolicy{
		ObjectStore: pb.GetObjectStore(),
		Vault:       pb.GetVault(),
		Grants:      pointers(&d.converter, "grants", pb.GetGrants(), decodeAccessGrant),
	}
}

func decodeAccessGrant(pb *environmentv1.AccessGrant) datagen.AccessGrant {
	return datagen.AccessGrant{Account: pb.GetAccount(), Permission: datagen.AccessPermission(pb.GetPermission())}
}

func (d *decoder) relationship(pb *environmentv1.Relationship) *datagen.Relationship {
	return &datagen.Relationship{
		Type:           datagen.RelationshipType(pb.GetType()),
		From:           decodeEndpoint(pb.GetFrom()),
		To:             decodeEndpoint(pb.GetTo()),
		Requirement:    pb.GetRequirement(),
		Needed:         d.int("relationships.needed", pb.GetNeeded()),
		Effect:         datagen.FailureEffect(pb.GetEffect()),
		Standby:        pb.GetStandby(),
		Protocol:       pb.GetProtocol(),
		Transport:      pb.GetTransport(),
		Port:           d.int("relationships.port", pb.GetPort()),
		OpenedByTarget: pb.GetOpenedByTarget(),
	}
}

func decodeUserProgram(pb *environmentv1.UserProgram) *datagen.UserProgram {
	return &datagen.UserProgram{Runtime: pb.GetRuntime(), Name: pb.GetName(), Version: pb.GetVersion()}
}

func (d *decoder) changeEvent(pb *environmentv1.ChangeEvent) *datagen.ChangeEvent {
	c := &datagen.ChangeEvent{
		Time:       d.time("change_events.time", pb.GetTime()),
		Kind:       datagen.ChangeKind(pb.GetKind()),
		Target:     decodeEndpoint(pb.GetTarget()),
		Subject:    pb.GetSubject(),
		From:       pb.GetFrom(),
		To:         pb.GetTo(),
		Outage:     time.Duration(pb.GetOutage()),
		Lasts:      time.Duration(pb.GetLasts()),
		Rate:       pb.GetRate(),
		ErrorShare: pb.GetErrorShare(),
		Latency:    pb.GetLatency(),
		Peers:      pointers(&d.converter, "peers", pb.GetPeers(), decodeEndpoint),
		PeerRate:   pb.GetPeerRate(),
	}
	if pb.GetOs() != nil {
		os := decodeOSInfo(pb.GetOs())
		c.OS = &os
	}
	return c
}

func (d *decoder) failure(pb *environmentv1.Failure) *datagen.Failure {
	return &datagen.Failure{
		ID:         pb.GetId(),
		Time:       d.time("failures.time", pb.GetTime()),
		Kind:       datagen.FailureKind(pb.GetKind()),
		Subject:    pb.GetSubject(),
		Targets:    pointers(&d.converter, "targets", pb.GetTargets(), decodeEndpoint),
		State:      datagen.FailureState(pb.GetState()),
		Lead:       time.Duration(pb.GetLead()),
		Lasts:      time.Duration(pb.GetLasts()),
		ErrorShare: pb.GetErrorShare(),
		Latency:    pb.GetLatency(),
		Rate:       pb.GetRate(),
		Failover:   time.Duration(pb.GetFailover()),
		Component:  pb.GetComponent(),
		Feeds:      texts(pb.GetFeeds()),
	}
}

func (d *decoder) traffic(pb *environmentv1.Traffic) *datagen.Traffic {
	return &datagen.Traffic{Start: d.time("traffic.start", pb.GetStart()), Seed: pb.GetSeed()}
}

func decodePartition(pb *environmentv1.Partition) *datagen.Partition {
	return &datagen.Partition{Instance: pb.GetInstance(), MachineIDs: texts(pb.GetMachineIds())}
}

func decodeEndpoint(pb *environmentv1.RelationshipEndpoint) datagen.Endpoint {
	return datagen.Endpoint{MachineID: pb.GetMachineId(), Software: pb.GetSoftware()}
}
