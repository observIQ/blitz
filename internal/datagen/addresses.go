package datagen

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"net"
	"net/netip"
	"slices"
)

const (
	// Added subnets are 10.11.0.0/24 to 10.29.255.0/24. The default ones are in
	// 10.10.0.0/16, and those for a higher NetworkCount start at 10.30.0.0/24.
	firstAddedSubnet = 11 << 8
	lastAddedSubnet  = 29<<8 | 255
)

// subnet is a network that machines get addresses in.
type subnet struct {
	network *NetworkIdentity
	prefix  netip.Prefix
	ipv6    netip.Prefix // zero without an IPv6 range
	gateway netip.Addr
	full    bool
	// more are the subnets added because this one is full, in order.
	more []*subnet
}

func newSubnet(n *NetworkIdentity) (*subnet, error) {
	if err := n.Validate(); err != nil {
		return nil, fmt.Errorf("network %q: %w", n.ID, err)
	}
	prefix, err := netip.ParsePrefix(n.CIDR)
	if err != nil {
		// Safety net: Validate parsed it.
		return nil, fmt.Errorf("network %q: %w", n.ID, err)
	}
	var ipv6 netip.Prefix
	if n.IPv6CIDR != "" {
		if ipv6, err = netip.ParsePrefix(n.IPv6CIDR); err != nil {
			// Safety net: Validate parsed it.
			return nil, fmt.Errorf("network %q: %w", n.ID, err)
		}
	}
	gateway, _ := netip.ParseAddr(n.Gateway) // without one, no address equals the zero value
	return &subnet{network: n, prefix: prefix.Masked(), ipv6: ipv6.Masked(), gateway: gateway}, nil
}

// hosts returns the lowest address after the network address, and how many
// there are up to the broadcast address.
func (s *subnet) hosts() (first, count uint32) {
	size := uint64(1) << (32 - s.prefix.Bits())
	return ipv4Number(s.prefix.Addr()) + 1, uint32(size - 2) // #nosec G115 -- at most 2^32-2
}

// contains reports whether addr is in the subnet, reserved ones included.
func (s *subnet) contains(addr netip.Addr) bool {
	return s.prefix.Contains(addr) || s.ipv6.Contains(addr)
}

// admits reports whether a machine may have addr in the subnet.
func (s *subnet) admits(addr netip.Addr) bool {
	if !s.contains(addr) || addr == s.gateway {
		return false
	}
	if addr.Is6() {
		id := interfaceIDOf(addr)
		return id == usableInterfaceID(id)
	}
	first, count := s.hosts()
	at := ipv4Number(addr)
	return at >= first && at-first < count
}

func ipv4Number(a netip.Addr) uint32 {
	b := a.As4()
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

func ipv4Addr(n uint32) netip.Addr {
	return netip.AddrFrom4([4]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}) // #nosec G115 -- one byte each
}

// interfaceIDOf returns the lower half of an IPv6 address.
func interfaceIDOf(a netip.Addr) uint64 {
	b := a.As16()
	return binary.BigEndian.Uint64(b[8:])
}

// usableInterfaceID returns id, or the next one after it when it is reserved.
// https://www.iana.org/assignments/ipv6-interface-ids lists those (RFC 5453).
func usableInterfaceID(id uint64) uint64 {
	switch {
	case id == 0: // subnet-router anycast, RFC 4291
		return 1
	case id >= 0x0200_5eff_fe00_0000 && id <= 0x0200_5eff_feff_ffff: // IANA Ethernet block, RFC 4291
		return 0x0200_5eff_ff00_0000
	case id >= 0xfdff_ffff_ffff_ff80 && id <= 0xfdff_ffff_ffff_ffff: // subnet anycast, RFC 2526
		return 0xfe00_0000_0000_0000
	}
	return id
}

// addressBook makes the addresses of an environment's machines unique. The
// stages that build machines draw addresses without looking at each other, and
// the book gives another one to a machine that drew one it cannot have.
type addressBook struct {
	env *Environment
	// planned are the networks from before any was added. Stages that draw a
	// network draw from these, so an added one shifts no draw.
	planned []*NetworkIdentity
	subnets map[string]*subnet // by network ID
	vlans   vlanNumbers
	next    int // the next subnet to add, as its second and third octets

	ips  map[netip.Addr]bool
	macs map[string]bool
}

func newAddressBook(env *Environment) (*addressBook, error) {
	b := &addressBook{
		env: env, planned: slices.Clone(env.Networks), subnets: map[string]*subnet{}, vlans: vlanNumbers{},
		next: firstAddedSubnet, ips: map[netip.Addr]bool{}, macs: map[string]bool{},
	}
	for _, n := range env.Networks {
		s, err := newSubnet(n)
		if err != nil {
			return nil, err
		}
		b.subnets[n.ID] = s
		b.vlans[n.VLAN] = true
	}
	return b, nil
}

// assign gives machines addresses that no other machine has, and adds subnets
// for those that do not fit. A machine keeps what it drew, unless one from an
// earlier call or one before it in machines has it, or it is reserved. Of a drawn
// IPv6 address it keeps the interface ID. The rest comes from its subnet.
//
// What a machine gets instead follows from its MAC address and from what is
// taken. It draws from no RNG.
func (b *addressBook) assign(machines ...Machine) error {
	var ifaces []*NetworkInterface
	for _, m := range machines {
		ifaces = append(ifaces, m.interfaces()...)
	}
	// All of the machines first claim what they drew, so none loses it to one
	// that needs a replacement.
	var ipv4, mac []*NetworkInterface
	for _, i := range ifaces {
		if i.MACAddress != "" && !claim(b.macs, i.MACAddress) {
			mac = append(mac, i)
		}
		if i.IPv4 != "" {
			addr, err := netip.ParseAddr(i.IPv4)
			if err != nil {
				return fmt.Errorf("IPv4 address: %w", err)
			}
			s := b.subnets[i.SubnetID]
			if s == nil {
				return fmt.Errorf("address %s is in subnet %q, which does not exist", i.IPv4, i.SubnetID)
			}
			if !s.admits(addr) || !claim(b.ips, addr) {
				ipv4 = append(ipv4, i)
			}
		}
	}
	for _, i := range mac {
		if err := b.replaceMAC(i); err != nil {
			return err
		}
	}
	for _, i := range ipv4 {
		if err := b.replaceIPv4(i); err != nil {
			return err
		}
	}
	for _, i := range ifaces { // now that each is in its final subnet
		if err := b.placeIPv6(i); err != nil {
			return err
		}
	}
	return nil
}

// include makes networks known that a Contributor has added to the environment.
func (b *addressBook) include(networks []*NetworkIdentity) error {
	for _, n := range networks {
		s, err := newSubnet(n)
		if err != nil {
			return err // Safety net: the networks are checked.
		}
		b.subnets[n.ID] = s
		b.vlans[n.VLAN] = true
	}
	return nil
}

// addresses lists what no other machine can have.
func (i *NetworkInterface) addresses() []string {
	return slices.DeleteFunc([]string{i.IPv4, i.IPv6, i.MACAddress}, func(address string) bool { return address == "" })
}

// release gives back the addresses of a machine that keeps them only if nobody else
// takes them, or that is no longer there.
func (b *addressBook) release(m Machine) {
	for _, i := range m.interfaces() {
		delete(b.macs, i.MACAddress)
		for _, ip := range []string{i.IPv4, i.IPv6} {
			if addr, err := netip.ParseAddr(ip); err == nil {
				delete(b.ips, addr)
			}
		}
		if s := b.subnets[i.SubnetID]; s != nil {
			s.full = false
		}
	}
}

// reserve claims the valid addresses that an interface has.
func (b *addressBook) reserve(i *NetworkInterface) {
	if i.MACAddress != "" {
		b.macs[i.MACAddress] = true
	}
	for _, ip := range []string{i.IPv4, i.IPv6} {
		if addr, err := netip.ParseAddr(ip); err == nil {
			b.ips[addr] = true
		}
	}
}

// fill gives an interface the MAC and IPv4 address that it lacks. One that names its
// subnet, or has an address in it, stays there.
func (b *addressBook) fill(port openPort) error {
	if port.MACAddress == "" {
		port.MACAddress = RandomMAC(port.r)
		if err := b.replaceMAC(port.NetworkInterface); err != nil {
			return err // Safety net: RandomMAC makes valid ones.
		}
	}
	if port.IPv4 != "" || port.dataPort {
		return nil
	}
	if !port.inSubnet {
		return b.replaceIPv4(port.NetworkInterface)
	}
	s := b.subnets[port.SubnetID]
	addr, ok := b.free(s, addressKey(port.NetworkInterface))
	if !ok {
		return fmt.Errorf("the subnet %q, %s, has no free IPv4 address left", port.SubnetID, s.network.CIDR)
	}
	port.set(addr, s.network)
	return nil
}

// claim takes key, unless it is taken.
func claim[K comparable](taken map[K]bool, key K) bool {
	if taken[key] {
		return false
	}
	taken[key] = true
	return true
}

// replaceMAC counts up in the half of the address that a vendor numbers its
// interfaces with, so the other half stays.
func (b *addressBook) replaceMAC(i *NetworkInterface) error {
	mac, err := net.ParseMAC(i.MACAddress)
	if err != nil {
		return err
	}
	for !claim(b.macs, mac.String()) {
		for at := len(mac) - 1; at >= len(mac)-3; at-- {
			mac[at]++
			if mac[at] != 0 {
				break
			}
		}
	}
	i.MACAddress = mac.String()
	return nil
}

// replaceIPv4 gives i a free address in its subnet, or else in one added for
// that subnet.
func (b *addressBook) replaceIPv4(i *NetworkInterface) error {
	key := addressKey(i)
	drawn := b.subnets[i.SubnetID]
	for _, s := range append([]*subnet{drawn}, drawn.more...) {
		if addr, ok := b.free(s, key); ok {
			i.set(addr, s.network)
			return nil
		}
	}
	added, err := b.add(drawn)
	if err != nil {
		return fmt.Errorf("network %q is full: %w", drawn.network.Name, err)
	}
	addr, _ := b.free(added, key) // it is empty
	i.set(addr, added.network)
	return nil
}

// addressKey decides which free address i gets. It follows from the MAC address, as for
// DHCP servers, so the addresses of a subnet are not in list order.
func addressKey(i *NetworkInterface) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(i.MACAddress))
	return mix64(h.Sum64())
}

// placeIPv6 moves the IPv6 address of i into the range of its subnet. The
// interface ID stays, as a random or stable opaque one (RFC 7217) names no
// vendor and no subnet. In an IPv4-only subnet, i has no IPv6 address.
func (b *addressBook) placeIPv6(i *NetworkInterface) error {
	if i.IPv6 == "" {
		return nil
	}
	drawn, err := netip.ParseAddr(i.IPv6)
	if err != nil {
		return fmt.Errorf("IPv6 address: %w", err)
	}
	s := b.subnets[i.SubnetID]
	if s == nil {
		return fmt.Errorf("address %s is in subnet %q, which does not exist", i.IPv6, i.SubnetID)
	}
	if !s.ipv6.IsValid() {
		i.IPv6 = ""
		return nil
	}
	address := s.ipv6.Addr().As16()
	for id := interfaceIDOf(drawn); ; id++ {
		id = usableInterfaceID(id)
		binary.BigEndian.PutUint64(address[8:], id)
		if addr := netip.AddrFrom16(address); s.admits(addr) && claim(b.ips, addr) {
			i.IPv6 = addr.String()
			return nil
		}
	}
}

func (i *NetworkInterface) set(addr netip.Addr, n *NetworkIdentity) {
	i.IPv4 = addr.String()
	if i.SubnetID != n.ID && i.VLAN != 0 { // a management interface has none
		i.VLAN = n.VLAN
	}
	i.SubnetID = n.ID
}

// free takes the first free address of s from the one key points at on.
func (b *addressBook) free(s *subnet, key uint64) (netip.Addr, bool) {
	if s.full {
		return netip.Addr{}, false
	}
	first, count := s.hosts()
	start := key % uint64(count)
	for n := range uint64(count) {
		addr := ipv4Addr(first + uint32((start+n)%uint64(count))) // #nosec G115 -- less than count
		if s.admits(addr) && claim(b.ips, addr) {
			return addr, true
		}
	}
	s.full = true
	return netip.Addr{}, false
}

// add adds a /24 like s to the environment, with a name, an ID and a range of its
// own, and with the next free VLAN.
func (b *addressBook) add(s *subnet) (*subnet, error) {
	n := *s.network
	n.Name = fmt.Sprintf("%s-%02d", s.network.Name, len(s.more)+2)
	n.DNSServers = slices.Clone(s.network.DNSServers)
	for number := len(b.env.Networks) + 1; ; number++ {
		n.ID = fmt.Sprintf("net-%02d", number)
		if b.subnets[n.ID] == nil {
			break
		}
	}

	for ; b.next <= lastAddedSubnet; b.next++ {
		second, third := b.next>>8, b.next&255
		n.CIDR = fmt.Sprintf("10.%d.%d.0/24", second, third)
		prefix := netip.MustParsePrefix(n.CIDR)
		if n.IPv6CIDR != "" {
			n.IPv6CIDR = fmt.Sprintf("fd00:10:%d:%d::/64", second, third) // as the default ones
		}
		ipv6, _ := netip.ParsePrefix(n.IPv6CIDR) // without one, nothing overlaps
		overlaps := func(o *NetworkIdentity) bool {
			return b.subnets[o.ID].prefix.Overlaps(prefix) || b.subnets[o.ID].ipv6.Overlaps(ipv6)
		}
		if slices.ContainsFunc(b.env.Networks, overlaps) {
			continue
		}
		n.Gateway = fmt.Sprintf("10.%d.%d.1", second, third)
		break
	}
	if b.next > lastAddedSubnet {
		return nil, errors.New("no room for another subnet, so configure fewer machines")
	}

	if s.network.VLAN != 0 { // 0 is a network without VLANs
		n.VLAN = b.vlans.next(s.network.VLAN)
	}

	added, err := newSubnet(&n)
	if err != nil {
		return nil, err // safety net: the values above are valid
	}
	b.next++
	b.subnets[n.ID] = added
	s.more = append(s.more, added)
	b.env.Networks = append(b.env.Networks, &n)
	return added, nil
}

// interfaces lists the network interfaces of the machine, the one with its
// address first. A new kind of machine needs a case here.
func (m Machine) interfaces() []*NetworkInterface {
	var out []*NetworkInterface
	management := func(i *NetworkInterface) {
		if i != nil {
			out = append(out, i)
		}
	}
	ports := func(list []NetworkInterface) {
		for i := range list {
			out = append(out, &list[i])
		}
	}
	switch id := m.Identity.(type) {
	case *SystemIdentity:
		ports(id.Interfaces)
	case *StorageSystemIdentity:
		management(id.ManagementInterface)
	case *NetworkSystemIdentity:
		management(id.ManagementInterface)
		ports(id.Interfaces)
	case *ObjectStoreIdentity:
		management(id.ManagementInterface)
	case *BackupApplianceIdentity:
		management(id.ManagementInterface)
	case *HCINodeIdentity:
		management(id.ManagementInterface)
	case *MainframeIdentity:
		management(id.ManagementInterface)
	case *EdgeGatewayIdentity:
		management(id.ManagementInterface)
	}
	return out
}

// ValidateAddresses reports two machines with one IP or MAC address, a multicast
// address, and an IP address that is reserved in the subnet its interface names,
// or not in it. An address or a subnet may be left out.
func ValidateAddresses(env *Environment) error {
	networks := make(map[string]*NetworkIdentity, len(env.Networks))
	for _, n := range env.Networks {
		networks[n.ID] = n
	}
	subnets := map[string]*subnet{} // the ones in use
	owner := map[string]string{}
	for _, m := range env.Machines() {
		// Only machines count: interfaces of one, such as a bond's, can share.
		own := func(address string) error {
			if other, taken := owner[address]; taken && other != m.ID {
				return fmt.Errorf("%s and %s both have the address %s", other, m.ID, address)
			}
			owner[address] = m.ID
			return nil
		}
		for _, i := range m.interfaces() {
			if i.MACAddress != "" {
				mac, err := net.ParseMAC(i.MACAddress)
				if err != nil {
					return fmt.Errorf("%s has the MAC address %q: %w", m.ID, i.MACAddress, err)
				}
				if err := own(mac.String()); err != nil {
					return err
				}
			}
			var ips []netip.Addr
			if i.IPv4 != "" {
				addr, err := netip.ParseAddr(i.IPv4)
				if err != nil || !addr.Is4() {
					return fmt.Errorf("%s has %q, which is not an IPv4 address", m.ID, i.IPv4)
				}
				ips = append(ips, addr)
			}
			if i.IPv6 != "" {
				addr, err := netip.ParseAddr(i.IPv6)
				if err != nil || !addr.Is6() {
					return fmt.Errorf("%s has %q, which is not an IPv6 address", m.ID, i.IPv6)
				}
				ips = append(ips, addr)
			}
			for _, addr := range ips {
				if err := own(addr.String()); err != nil {
					return err
				}
				if addr.IsMulticast() {
					return fmt.Errorf("%s has the multicast address %s", m.ID, addr)
				}
				if i.SubnetID == "" {
					continue
				}
				s := subnets[i.SubnetID]
				if s == nil {
					n := networks[i.SubnetID]
					if n == nil {
						return fmt.Errorf("%s is in subnet %q, which does not exist", m.ID, i.SubnetID)
					}
					var err error
					if s, err = newSubnet(n); err != nil {
						return err
					}
					subnets[i.SubnetID] = s
				}
				switch {
				case !s.contains(addr):
					return fmt.Errorf("%s has the address %s, which is not in subnet %q", m.ID, addr, i.SubnetID)
				case !s.admits(addr):
					return fmt.Errorf("%s has the address %s, which is reserved in subnet %q", m.ID, addr, i.SubnetID)
				}
			}
		}
	}
	return nil
}
