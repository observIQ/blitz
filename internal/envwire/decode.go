package envwire

import (
	"fmt"

	"github.com/observiq/blitz/internal/datagen"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
)

type decoder struct {
	converter
	users map[string]*datagen.UserIdentity
}

func (d *decoder) int(name string, v int64) int { return intFrom[int](&d.converter, name, v) }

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
	}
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
		Vendor: datagen.StorageVendor(pb.GetVendor()),
		Model:  pb.GetModel(),
		Serial: pb.GetSerial(),
		OS:     optional(pb.GetOs(), decodeApplianceOS),
		WWN:    pb.GetWwn(),
		IQN:    pb.GetIqn(),
		WWPN:   texts(pb.GetWwpn()),
		NAA:    pb.GetNaa(),
		Capacity: datagen.StorageCapacity{
			RawCapacityTB:       pb.GetCapacity().GetRawCapacityTb(),
			UsableCapacityTB:    pb.GetCapacity().GetUsableCapacityTb(),
			EffectiveCapacityTB: pb.GetCapacity().GetEffectiveCapacityTb(),
			DataReductionRatio:  pb.GetCapacity().GetDataReductionRatio(),
		},
		Controllers:         pointers(c, "controllers", pb.GetControllers(), decodeStorageController),
		Shelves:             pointers(c, "shelves", pb.GetShelves(), d.storageShelf),
		Drives:              pointers(c, "drives", pb.GetDrives(), decodeStorageDrive),
		AdminUserRef:        d.user("storage_systems.admin_username", pb.GetAdminUsername()),
		ManagementInterface: optional(pb.GetManagementInterface(), d.networkInterface),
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
