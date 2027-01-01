package datagen

import (
	"cmp"
	"crypto/sha1" // #nosec G505 -- Windows defines service SIDs with it
	"encoding/binary"
	"fmt"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

const (
	ridKRBTGT            = 502
	ridDomainUsers       = 513
	ridDomainComputers   = 515
	ridDomainControllers = 516
	ridCertPublishers    = 517
	// firstNewRID is above the RIDs of generated users and groups. Machines
	// take the even ones from here and service accounts the odd ones, so more
	// of either changes no SID.
	firstNewRID = 100_000

	netBIOSNameLength = 15

	passwordDays        = 42 // the default domain policy's maximum age, also in Samba (maxPwdAge in its provision_basedn_modify.ldif)
	managedPasswordDays = 30 // how often computers and gMSAs change theirs
	krbtgtPasswordDays  = 180
	accessKeyDays       = 365
	accessKeyLength     = 20
	certificateYears    = 1
	certificateMaxAge   = 364 // days, so every certificate is valid for at least one more
)

const (
	appIIS          = "Internet Information Services"
	appSharePoint   = "Microsoft SharePoint Server 2019"
	appSQLServer    = "Microsoft SQL Server 2019"
	appMySQL        = "MySQL"
	appRedis        = "Redis"
	appDb2          = "IBM Db2"
	appOracle       = "Oracle Database 19c"
	appNodeJS       = "Node.js"
	appOpenJDK      = "OpenJDK Runtime Environment"
	appCertificates = "Active Directory Certificate Services"

	serviceKDC       = "KDC"
	serviceCA        = "CertSvc"
	serviceTime      = "W32Time"
	serviceSQLServer = "MSSQLSERVER"
	virtualPrefix    = `NT SERVICE\`
	appPoolPrefix    = `IIS APPPOOL\`
	accountKRBTGT    = "krbtgt"
	accountAppPool   = appPoolPrefix + "DefaultAppPool" // of the default web site
	accountSQLServer = virtualPrefix + serviceSQLServer
)

// hostAccounts are the accounts that applications bring to each machine they
// are installed on.
var hostAccounts = map[string]string{
	appSQLServer:        accountSQLServer,
	AppPostgreSQL:       "postgres",
	appMySQL:            "mysql",
	appRedis:            "redis",
	appDb2:              "db2inst1",
	appOracle:           "oracle",
	AppNginx:            "www-data",
	AppApacheHTTPServer: "www-data",
}

// hostAccountsOf are the ones that have another name on an OS.
var hostAccountsOf = map[OSType]map[string]string{
	OSFreeBSD: {AppNginx: "www"},
	OSOpenBSD: {AppNginx: "www", AppPostgreSQL: "_postgresql"},
	OSSolaris: {AppApacheHTTPServer: "webservd"},
}

// redHatAccounts are the ones that have another name on RHEL and Fedora.
var redHatAccounts = map[string]string{AppNginx: "nginx", AppApacheHTTPServer: "apache"}

// hostAccount is the account that an application runs as on an OS, or empty.
func hostAccount(os OSInfo, app string) string {
	if os.Name == "Red Hat Enterprise Linux" || os.Name == "Fedora Linux" {
		if account := redHatAccounts[app]; account != "" {
			return account
		}
	}
	return cmp.Or(hostAccountsOf[os.Type][app], hostAccounts[app])
}

// sharedAccounts are the accounts that an application's machines in one tier
// have in common. IIS runs its sites as one, SharePoint requires a domain user
// for its farm, and the two runtimes run programs that keep files in an object
// store.
var sharedAccounts = map[string]struct {
	name string
	kind ServiceAccountKind
}{
	appIIS:        {"iis", ServiceAccountGroupManaged},
	appSharePoint: {"sp", ServiceAccountDomainUser},
	appNodeJS:     {"node", ServiceAccountObjectStore},
	appOpenJDK:    {"java", ServiceAccountObjectStore},
}

// tierCodes keep account names within Active Directory's limits.
var tierCodes = map[DeploymentTier]string{TierProd: "prod", TierStaging: "stage", TierTest: "test", TierDev: "dev"}

// webApps are the applications that serve HTTPS.
var webApps = []string{appIIS, AppNginx, AppApacheHTTPServer}

// storeRoles are the administrative roles of IBM Cloud Object Storage, with
// the department that would hold each and the most members it gets.
var storeRoles = []struct {
	name, department string
	members          int
}{
	{"Super User", "IT", 1},
	{"System Administrator", "IT", 2},
	{"Security Officer", "Security", 1},
	{"Operator", "Operations", 2},
	{"Vault Provisioner", "IT", 1},
}

// securityAssigner derives the security identities from the rest of env. Each
// one has its own RNG, so a machine more or less changes no other's.
type securityAssigner struct {
	env  *Environment
	seed int64
	now  time.Time
	// staffOf is what staff returned, by department.
	staffOf map[string][]string
}

// assignSecurity gives env its directory, accounts, credentials, certificates
// and access rights.
func assignSecurity(env *Environment, seed int64, now time.Time) {
	a := &securityAssigner{env: env, seed: seed, now: now}
	env.Directory = a.directory()
	env.ServiceAccounts = a.serviceAccounts()
	env.Credentials = a.credentials()
	env.Certificates = a.certificates()
	env.AccessRoles = a.accessRoles()
	env.AccessPolicies = a.accessPolicies()
}

func (a *securityAssigner) rng(kind, name string) *rand.Rand {
	return seededRNG(a.seed, kind+"/"+name)
}

// staff lists the usernames of a department, or everyone's when it is empty.
func (a *securityAssigner) staff(department string) []string {
	if known, ok := a.staffOf[department]; ok {
		return known
	}
	var in, all []string
	for _, u := range a.env.Users {
		all = append(all, u.Username)
		if u.Department == department {
			in = append(in, u.Username)
		}
	}
	if len(in) == 0 {
		in = all
	}
	if a.staffOf == nil {
		a.staffOf = map[string][]string{}
	}
	a.staffOf[department] = in
	return in
}

// owner picks who in IT is responsible for something.
func (a *securityAssigner) owner(r *rand.Rand) string {
	if it := a.staff("IT"); len(it) > 0 {
		return oneOf(r, it)
	}
	return "" // safety net: a generated environment has users
}

func (a *securityAssigner) sid(rid int) string {
	return fmt.Sprintf("%s-%d", a.env.Domain.DomainSID, rid)
}

// directory returns nil when there is no domain.
func (a *securityAssigner) directory() *Directory {
	if a.env.Domain == nil {
		return nil
	}
	d := &Directory{}
	domain := a.env.Domain
	names := map[string]bool{}
	for i, s := range a.env.Systems {
		name := netBIOSComputerName(s.Hostname, names)
		names[name] = true
		account := &ComputerAccount{
			Hostname:              s.Hostname,
			SAMAccountName:        name + "$",
			SID:                   a.sid(firstNewRID + 2*i),
			DN:                    "CN=" + name + "," + s.OUPath,
			UserAccountControl:    UACWorkstationTrustAccount,
			PrimaryGroupID:        ridDomainComputers,
			ServicePrincipalNames: []string{"HOST/" + name, "HOST/" + s.FQDN},
		}
		d.ComputerAccounts = append(d.ComputerAccounts, account)
		if s.runs(appSQLServer) || s.runsService(serviceSQLServer) {
			account.ServicePrincipalNames = append(account.ServicePrincipalNames, "MSSQLSvc/"+s.FQDN, "MSSQLSvc/"+s.FQDN+":1433")
		}
		if s.Role != RoleDC {
			continue
		}
		dc := &DomainController{
			Hostname:      s.Hostname,
			Site:          a.directorySite(s),
			GlobalCatalog: true, // as Microsoft advises for a forest of one domain
			DSAGUID:       randomUUID(a.rng("dsa", s.Hostname)),
		}
		if len(d.DomainControllers) == 0 {
			// Installing a domain gives its first controller every role.
			// assignClocks makes the same one the PDC emulator.
			dc.FSMORoles = []FSMORole{FSMOSchemaMaster, FSMODomainNamingMaster, FSMORIDMaster, FSMOPDCEmulator, FSMOInfrastructureMaster}
			if domain.CA != nil {
				d.CAHost = s.Hostname
			}
		}
		d.DomainControllers = append(d.DomainControllers, dc)
		account.UserAccountControl = UACServerTrustAccount | UACTrustedForDelegation
		account.PrimaryGroupID = ridDomainControllers
		names := controllerSPNs
		if domain.Type == DomainSamba {
			names = sambaControllerSPNs
		}
		account.ServicePrincipalNames = append(account.ServicePrincipalNames, names(name, s.FQDN, dc.DSAGUID, domain)...)
	}
	a.keepOneCA(d.CAHost)
	a.addComputerGroups(d)
	d.OrganizationalUnits = a.organizationalUnits()
	return d
}

// keepOneCA leaves the software of the domain's CA on its host only. Every controller
// is drawn with the service, and some with the application. The security seed changes no
// software, so the date of an added application comes from the hostname alone.
func (a *securityAssigner) keepOneCA(host string) {
	isCA := func(app *ApplicationIdentity) bool { return app.Name == appCertificates }
	for _, s := range a.env.Systems {
		switch {
		case s.Role != RoleDC:
		case s.Hostname != host:
			s.Services = slices.DeleteFunc(slices.Clone(s.Services), func(v *ServiceIdentity) bool { return v.Name == serviceCA })
			s.Applications = slices.DeleteFunc(slices.Clone(s.Applications), isCA)
		case !s.runs(appCertificates):
			i := slices.IndexFunc(dcApps, func(t appTemplate) bool { return t.name == appCertificates })
			s.Applications = append(slices.Clone(s.Applications), dcApps[i].install(seededRNG(0, host), host))
		}
	}
}

// addComputerGroups lists the computers in the groups they are in: the primary one of
// each, and Cert Publishers for the one with the CA, whose installation adds it.
func (a *securityAssigner) addComputerGroups(d *Directory) {
	members := map[int][]string{}
	for _, c := range d.ComputerAccounts {
		members[c.PrimaryGroupID] = append(members[c.PrimaryGroupID], c.SID)
		if c.Hostname == d.CAHost {
			members[ridCertPublishers] = append(members[ridCertPublishers], c.SID)
		}
	}
	for _, bg := range computerGroups {
		g := bg.in(a.env.Domain)
		g.MemberSIDs = members[bg.rid]
		a.env.Groups = append(a.env.Groups, g)
	}
}

// directorySite maps a controller's physical site to a directory site: the main
// site to the first one, any other to the last.
func (a *securityAssigner) directorySite(s *SystemIdentity) string {
	sites := a.env.Domain.Sites
	if s.Location == nil || s.Location.Site == mainSite {
		return sites[0]
	}
	return sites[len(sites)-1]
}

// organizationalUnits lists the OUs in the names of users, groups and machines,
// and the one every domain has.
func (a *securityAssigner) organizationalUnits() []*OrganizationalUnit {
	dns := []string{"OU=Domain Controllers," + domainToDC(a.env.Domain.Name)}
	parent := func(dn string) {
		_, in, _ := strings.Cut(dn, ",")
		dns = append(dns, in)
	}
	for _, u := range a.env.Users {
		parent(u.DN)
	}
	for _, g := range a.env.Groups {
		parent(g.DN)
	}
	for _, s := range a.env.Systems {
		dns = append(dns, s.OUPath)
	}
	slices.Sort(dns)
	var out []*OrganizationalUnit
	for _, dn := range slices.Compact(dns) {
		first, _, _ := strings.Cut(dn, ",")
		if name, ok := strings.CutPrefix(first, "OU="); ok { // not a container, such as CN=Users
			out = append(out, &OrganizationalUnit{Name: name, DN: dn})
		}
	}
	return out
}

// netBIOSComputerName is hostname as Windows shortens it for the machine's
// account. A name that is taken ends in a number instead.
func netBIOSComputerName(hostname string, taken map[string]bool) string {
	shorten := func(length int) string {
		name := strings.ToUpper(hostname)
		return strings.TrimRight(name[:min(len(name), length)], "-")
	}
	name := shorten(netBIOSNameLength)
	for n := 2; taken[name]; n++ {
		number := strconv.Itoa(n)
		name = shorten(netBIOSNameLength-len(number)) + number
	}
	return name
}

// randomUUID returns a version 4 UUID.
func randomUUID(r *rand.Rand) string {
	h := []byte(randomHex(r, 16))
	h[12] = '4'
	h[16] = "89ab"[r.Intn(4)] // #nosec G404
	return formatUUID(string(h))
}

// controllerSPNs are the service principal names that a domain controller has
// besides those of any computer.
func controllerSPNs(name, fqdn, guid string, domain *DomainIdentity) []string {
	return []string{
		"HOST/" + fqdn + "/" + domain.NetBIOSName,
		"HOST/" + fqdn + "/" + domain.Name,
		"ldap/" + name,
		"ldap/" + name + "/" + domain.NetBIOSName,
		"ldap/" + fqdn,
		"ldap/" + fqdn + "/" + domain.NetBIOSName,
		"ldap/" + fqdn + "/" + domain.Name,
		"ldap/" + guid + "._msdcs." + domain.ForestName,
		"GC/" + fqdn + "/" + domain.ForestName,
		replicationSPN(guid, domain),
	}
}

func replicationSPN(guid string, domain *DomainIdentity) string {
	return "E3514235-4B06-11D1-AB04-00C04FC2DCD2/" + guid + "/" + domain.Name
}

func (a *securityAssigner) serviceAccounts() []*ServiceAccount {
	var out []*ServiceAccount
	joined := a.env.Domain != nil
	var dc string
	if joined {
		dc = domainToDC(a.env.Domain.Name)
	}
	if joined && len(a.env.Directory.DomainControllers) > 0 {
		account := &ServiceAccount{
			Name:     accountKRBTGT,
			Kind:     ServiceAccountDomainUser,
			Services: []string{serviceKDC},
			SID:      a.sid(ridKRBTGT),
			DN:       "CN=" + accountKRBTGT + ",CN=Users," + dc,
			// It cannot be enabled. Nobody signs in with it.
			UserAccountControl: UACNormalAccount | UACAccountDisable,
		}
		if a.env.Domain.Type == DomainSamba {
			// The controllers have the application in common, but not the name of its unit.
			account.Services, account.Applications = nil, []string{AppSamba}
		}
		for _, c := range a.env.Directory.DomainControllers {
			account.Hosts = append(account.Hosts, c.Hostname)
		}
		out = append(out, account)
	}

	shared := map[string]*ServiceAccount{}
	rid := firstNewRID + 1
	for i, s := range a.env.Systems {
		local := map[string]*ServiceAccount{}
		onHost := func(name string) *ServiceAccount {
			if local[name] == nil {
				account := &ServiceAccount{Name: name, Kind: ServiceAccountLocal, Hosts: []string{s.Hostname}}
				if service, ok := strings.CutPrefix(name, virtualPrefix); ok {
					account.Kind, account.SID = ServiceAccountVirtual, serviceSID(service)
				} else if pool, ok := strings.CutPrefix(name, appPoolPrefix); ok {
					account.Kind, account.SID = ServiceAccountVirtual, appPoolSID(pool)
				}
				local[name] = account
				out = append(out, account)
			}
			return local[name]
		}
		for _, v := range s.Services {
			if !builtInAccount(v.Account) {
				account := onHost(v.Account)
				account.Services = append(account.Services, v.Name)
			}
		}
		for _, app := range s.Applications {
			name := hostAccount(s.OSInfo, app.Name)
			if app.Name == appIIS && !joined {
				name = accountAppPool // the account that IIS sets up itself
			}
			if name != "" {
				account := onHost(name)
				account.Applications = append(account.Applications, app.Name)
			}
			template, ok := sharedAccounts[app.Name]
			if !ok || template.kind == ServiceAccountObjectStore && len(a.env.ObjectStores) == 0 || template.kind != ServiceAccountObjectStore && !joined {
				continue
			}
			if template.kind == ServiceAccountGroupManaged && a.env.Domain.Type == DomainSamba {
				template.kind = ServiceAccountDomainUser // Samba has none of the others before 4.21
			}
			name = "svc-" + template.name + "-" + tierCodes[s.Tier]
			account := shared[name]
			if account == nil {
				r := a.rng("service_account", name)
				account = &ServiceAccount{Name: name, Kind: template.kind, Applications: []string{app.Name}, Owner: a.owner(r)}
				switch template.kind {
				case ServiceAccountObjectStore:
					account.ObjectStore = oneOf(r, a.env.ObjectStores).Hostname
				case ServiceAccountGroupManaged:
					account.Name += "$"
					account.DN = "CN=" + name + ",CN=Managed Service Accounts," + dc
					account.UserAccountControl = UACWorkstationTrustAccount
				default:
					account.DN = "CN=" + name + ",CN=Users," + dc
					account.UserAccountControl = UACNormalAccount
				}
				if account.DN != "" {
					account.SID = a.sid(rid)
					rid += 2
				}
				shared[name] = account
				out = append(out, account)
			}
			account.Hosts = append(account.Hosts, s.Hostname)
			if app.Name == appIIS {
				computer := strings.TrimSuffix(a.env.Directory.ComputerAccounts[i].SAMAccountName, "$")
				account.ServicePrincipalNames = append(account.ServicePrincipalNames, "HTTP/"+computer, "HTTP/"+s.FQDN)
			}
		}
	}
	a.joinDomainUsers(out)
	return out
}

// joinDomainUsers adds the domain users among accounts to the group that has every one.
func (a *securityAssigner) joinDomainUsers(accounts []*ServiceAccount) {
	i := slices.IndexFunc(a.env.Groups, func(g *GroupIdentity) bool { return g.SID == a.sid(ridDomainUsers) })
	if i < 0 {
		return // safety net: GenerateGroups always makes it
	}
	for _, s := range accounts {
		if s.Kind == ServiceAccountDomainUser {
			a.env.Groups[i].MemberSIDs = append(a.env.Groups[i].MemberSIDs, s.SID)
		}
	}
}

// builtInAccount reports whether every machine has the account.
func builtInAccount(name string) bool {
	return name == "" || name == "root" || name == "LocalSystem" || strings.HasPrefix(name, `NT AUTHORITY\`)
}

// serviceSID returns the SID of the virtual account of a Windows service, which
// Windows computes from the service's name.
func serviceSID(service string) string { return virtualSID("S-1-5-80", strings.ToUpper(service)) }

// appPoolSID is serviceSID for the account of an IIS application pool.
func appPoolSID(pool string) string { return virtualSID("S-1-5-82", strings.ToLower(pool)) }

func virtualSID(sid, account string) string {
	var name []byte
	for _, c := range utf16.Encode([]rune(account)) {
		name = binary.LittleEndian.AppendUint16(name, c)
	}
	sum := sha1.Sum(name) // #nosec G401 -- an identifier, not protection
	for i := 0; i < len(sum); i += 4 {
		sid += fmt.Sprintf("-%d", binary.LittleEndian.Uint32(sum[i:]))
	}
	return sid
}

func (a *securityAssigner) credentials() []*Credential {
	var out []*Credential
	// add describes a value that was set at most maxDays ago, and that is
	// replaced after that time when it renews.
	add := func(kind CredentialKind, account string, maxDays int, renews bool) *Credential {
		id := string(kind) + "/" + account
		c := &Credential{ID: id, Kind: kind, Account: account, SetAt: a.ago(a.rng("credential", id), maxDays)}
		if renews {
			c.DueAt = c.SetAt.Add(days(maxDays))
		}
		out = append(out, c)
		return c
	}
	if a.env.Domain != nil {
		for _, u := range a.env.Users {
			add(CredentialUserPassword, u.Username, passwordDays, true)
		}
		controllers := a.sambaControllers()
		for _, c := range a.env.Directory.ComputerAccounts {
			if controllers[c.Hostname] {
				// Samba changes only the password of a member: winbindd plans a change for
				// ROLE_DOMAIN_MEMBER alone (source3/winbindd/winbindd_dual.c), and
				// "machine password timeout" in smb.conf(5) is about members too.
				password := add(CredentialComputerPassword, c.SAMAccountName, managedPasswordDays, false)
				password.SetAt, _ = a.sambaSetUp(c.Hostname)
				continue
			}
			add(CredentialComputerPassword, c.SAMAccountName, managedPasswordDays, true)
		}
	}
	for _, s := range a.env.ServiceAccounts {
		switch {
		case s.Name == accountKRBTGT:
			// Only an administrator changes it, twice a year at best.
			add(CredentialServiceAccountPassword, s.Name, krbtgtPasswordDays, false)
		case s.Kind == ServiceAccountDomainUser:
			add(CredentialServiceAccountPassword, s.Name, passwordDays, true)
		case s.Kind == ServiceAccountGroupManaged:
			add(CredentialServiceAccountPassword, s.Name, managedPasswordDays, true)
		case s.Kind == ServiceAccountObjectStore:
			c := add(CredentialAccessKey, s.Name, accessKeyDays, false)
			c.ID = accessKeyID(a.rng("access_key", s.Name))
		}
	}
	return out
}

// sambaControllers returns the hostnames of the domain controllers that run Samba.
func (a *securityAssigner) sambaControllers() map[string]bool {
	out := map[string]bool{}
	for _, s := range a.env.Systems {
		if s.Role == RoleDC && a.env.Domain.Type == DomainSamba {
			out[s.Hostname] = true
		}
	}
	return out
}

// sambaSetUp returns when a Samba controller was set up, which is when it got its password
// and made its certificate, and the RNG for the rest of the certificate.
func (a *securityAssigner) sambaSetUp(hostname string) (time.Time, *rand.Rand) {
	r := a.rng("certificate", systemID(hostname))
	return a.ago(r, sambaCertificateDays-1), r
}

func days(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }

// ago returns a time less than maxDays before now, in whole seconds.
func (a *securityAssigner) ago(r *rand.Rand, maxDays int) time.Time {
	age := time.Duration(r.Int63n(int64(days(maxDays)/time.Second))) * time.Second // #nosec G404
	return a.now.Add(-age).Truncate(time.Second)
}

// accessKeyID returns an access key ID as IBM Cloud Object Storage makes them:
// 20 letters and digits. It starts with a small letter, which no AWS key does.
func accessKeyID(r *rand.Rand) string {
	const small, all = "abcdefghijklmnopqrstuvwxyz", "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	id := []byte{small[r.Intn(len(small))]} // #nosec G404
	for len(id) < accessKeyLength {
		id = append(id, all[r.Intn(len(all))]) // #nosec G404
	}
	return string(id)
}

// certificates are those that the domain's CA issued, or in a Samba domain, those that
// the controllers made for themselves.
func (a *securityAssigner) certificates() []*ServerCertificate {
	if a.env.Domain == nil {
		return nil
	}
	var out []*ServerCertificate
	if a.env.Domain.Type == DomainSamba {
		for _, s := range a.env.Systems {
			if s.Role == RoleDC {
				from, r := a.sambaSetUp(s.Hostname)
				out = append(out, sambaCertificate(r, s, from))
			}
		}
		return out
	}
	issue := func(machine, service, app, template, fqdn string, otherNames ...string) {
		r := a.rng("certificate", machine+"/"+cmp.Or(service, app))
		from := a.ago(r, certificateMaxAge)
		out = append(out, &ServerCertificate{
			MachineID: machine, Service: service, Application: app, Template: template, Owner: a.owner(r),
			Cert: CertInfo{
				SubjectCN: fqdn,
				Issuer:    a.env.Domain.CA.CommonName,
				// RFC 5280 requires a positive number.
				SerialNumber: fmt.Sprintf("%02x", randRange(r, 1, 0x7f)) + randomHex(r, 7),
				Thumbprint:   randomHex(r, 20),
				ValidFrom:    from,
				ValidTo:      from.AddDate(certificateYears, 0, 0),
				SANs:         append([]string{fqdn}, otherNames...),
			},
		})
	}
	for _, m := range a.env.Machines() {
		switch id := m.Identity.(type) {
		case *SystemIdentity:
			if id.Role == RoleDC {
				// The template adds the names of the domain, by which clients accept a KDC.
				issue(m.ID, serviceKDC, "", "Kerberos Authentication", id.FQDN, a.env.Domain.Name, a.env.Domain.NetBIOSName)
			}
			for _, app := range webApps {
				if id.runs(app) {
					issue(m.ID, "", app, "Web Server", id.FQDN)
				}
			}
		case *ObjectStoreIdentity:
			issue(m.ID, "", "", "Web Server", id.FQDN) // for its S3 endpoint
		}
	}
	return out
}

func (a *securityAssigner) accessRoles() []*AccessRole {
	var out []*AccessRole
	for _, o := range a.env.ObjectStores {
		for _, role := range storeRoles {
			r := a.rng("access_role", o.Hostname+"/"+role.name)
			staff := a.staff(role.department)
			var members []string
			for _, i := range partialShuffle(r, len(staff), randRange(r, 1, role.members)) {
				members = append(members, staff[i])
			}
			out = append(out, &AccessRole{ObjectStore: o.Hostname, Name: role.name, Members: members})
		}
	}
	return out
}

// accessPolicies gives every account on an object store a vault to write to, as
// long as the store has that many, and some a look at another's in their tier.
func (a *securityAssigner) accessPolicies() []*AccessPolicy {
	var out []*AccessPolicy
	for _, o := range a.env.ObjectStores {
		var accounts []string
		for _, s := range a.env.ServiceAccounts {
			if s.ObjectStore == o.Hostname {
				accounts = append(accounts, s.Name)
			}
		}
		var vaults []*AccessPolicy
		for _, account := range accounts {
			if len(vaults) < max(o.Buckets, 1) {
				vaults = append(vaults, &AccessPolicy{ObjectStore: o.Hostname, Vault: strings.TrimPrefix(account, "svc-")})
			}
			last := vaults[len(vaults)-1]
			last.Grants = append(last.Grants, AccessGrant{account, AccessReadWrite})
		}
		for _, v := range vaults {
			tier := v.Vault[strings.LastIndex(v.Vault, "-"):]
			for _, account := range accounts {
				if strings.HasSuffix(account, tier) && !v.grants(account) && a.rng("access_grant", v.Vault+"/"+account).Intn(2) == 0 { // #nosec G404
					v.Grants = append(v.Grants, AccessGrant{account, AccessReadOnly})
				}
			}
		}
		out = append(out, vaults...)
	}
	return out
}

func (p *AccessPolicy) grants(account string) bool {
	return slices.ContainsFunc(p.Grants, func(g AccessGrant) bool { return g.Account == account })
}
