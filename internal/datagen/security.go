package datagen

import (
	"fmt"
	"time"
)

// Directory is what the domain's Active Directory holds besides Users and
// Groups.
type Directory struct {
	// OrganizationalUnits are the ones that the distinguished names of users,
	// groups and machines refer to.
	OrganizationalUnits []*OrganizationalUnit
	// DomainControllers are the systems with the dc role, in list order. Empty
	// when the fleet has none.
	DomainControllers []*DomainController
	// ComputerAccounts holds one account for each system, in list order.
	ComputerAccounts []*ComputerAccount
	// CAHost is the hostname of the system that runs the domain's CA. Empty
	// when the fleet has no domain controller, and in a Samba domain, which has no CA.
	CAHost string
}

// OrganizationalUnit is an OU of the domain.
type OrganizationalUnit struct {
	Name string // "Servers"
	DN   string // "OU=Servers,DC=contoso,DC=com"
}

// FSMORole is one of the operations master roles that a single domain
// controller holds.
type FSMORole string

// The operations master roles.
const (
	FSMOSchemaMaster         FSMORole = "schema_master"         // one per forest
	FSMODomainNamingMaster   FSMORole = "domain_naming_master"  // one per forest
	FSMORIDMaster            FSMORole = "rid_master"            // one per domain
	FSMOPDCEmulator          FSMORole = "pdc_emulator"          // one per domain
	FSMOInfrastructureMaster FSMORole = "infrastructure_master" // one per domain
)

// DomainController is what a system with the dc role is to the directory.
type DomainController struct {
	Hostname      string // references SystemIdentity.Hostname
	Site          string // one of DomainIdentity.Sites, the Active Directory site
	GlobalCatalog bool
	FSMORoles     []FSMORole
	DSAGUID       string // identifies its directory service agent
}

// Flags of the userAccountControl attribute.
const (
	UACAccountDisable          = 0x2
	UACNormalAccount           = 0x200
	UACWorkstationTrustAccount = 0x1000
	UACServerTrustAccount      = 0x2000
	UACTrustedForDelegation    = 0x80000
)

// ComputerAccount is a machine's account in the domain.
type ComputerAccount struct {
	Hostname              string // references SystemIdentity.Hostname
	SAMAccountName        string // "THOR-WEB-01$"
	SID                   string
	DN                    string // "CN=THOR-WEB-01,OU=Servers,DC=contoso,DC=com"
	UserAccountControl    int
	PrimaryGroupID        int // RID: 515 (Domain Computers) or 516 (Domain Controllers)
	ServicePrincipalNames []string
}

// ServiceAccountKind tells where a service account is defined.
type ServiceAccountKind string

// The kinds of service account.
const (
	ServiceAccountDomainUser   ServiceAccountKind = "domain_user"
	ServiceAccountGroupManaged ServiceAccountKind = "group_managed" // a gMSA
	ServiceAccountVirtual      ServiceAccountKind = "virtual"       // Windows, NT SERVICE\<service>
	ServiceAccountLocal        ServiceAccountKind = "local"         // in the machine's own user database
	ServiceAccountObjectStore  ServiceAccountKind = "object_store"  // on an object store
)

// ServiceAccount is an account that software runs as, or signs in to an object
// store with. Accounts that every machine of an OS has, such as root and
// LocalSystem, are not listed.
//
// A virtual or local account exists once on each machine, so Name alone does
// not identify it: use it with the one entry of Hosts.
type ServiceAccount struct {
	Name string // "svc-iis-prod$", "krbtgt", `NT SERVICE\MSSQLSERVER`, "postgres"
	Kind ServiceAccountKind
	// Hosts are the machines that use the account, by SystemIdentity.Hostname.
	// Each of them runs all of Services and Applications.
	Hosts        []string
	Services     []string // ServiceIdentity.Name
	Applications []string // ApplicationIdentity.Name
	// Owner is the username of the person responsible for the account. Empty
	// for one that software creates.
	Owner string

	// SID is empty for local and object store accounts.
	SID string
	// The rest of the directory's view, for the two domain kinds.
	DN                    string
	UserAccountControl    int
	ServicePrincipalNames []string

	// ObjectStore is the hostname of the store an object store account is on.
	ObjectStore string
}

// CredentialKind tells what a credential is, and so which list its Account is
// in.
type CredentialKind string

// The kinds of credential.
const (
	CredentialUserPassword           CredentialKind = "user_password"            // Account is a UserIdentity.Username
	CredentialComputerPassword       CredentialKind = "computer_password"        // a ComputerAccount.SAMAccountName
	CredentialServiceAccountPassword CredentialKind = "service_account_password" // the ServiceAccount.Name of a domain kind
	CredentialAccessKey              CredentialKind = "access_key"               // the ServiceAccount.Name of an object store account
)

// Credential describes a password or key, never its value: the simulation has
// no secret to leak. Certificates have their own type.
type Credential struct {
	// ID is unique in the environment. For an access key it is the access key
	// ID that requests carry, for a password "<kind>/<account>".
	ID      string
	Kind    CredentialKind
	Account string
	SetAt   time.Time // when the current value was set
	// DueAt is when the value expires or is replaced automatically. Zero when
	// nothing schedules that.
	DueAt time.Time
}

// ServerCertificate is a certificate of software on a machine, besides the machine's own
// SystemIdentity.Cert. The domain's CA issued it. A Samba domain has none, and its domain
// controllers make one for themselves.
type ServerCertificate struct {
	MachineID   string // references Machine.ID
	Service     string // ServiceIdentity.Name, or empty
	Application string // ApplicationIdentity.Name, or empty
	Template    string // the AD CS certificate template, "Web Server", or empty for one that the software made
	Owner       string // username of the person responsible for renewing it, or empty for such a one
	Cert        CertInfo
}

// AccessRole is an administrative role on an object store.
type AccessRole struct {
	ObjectStore string   // references ObjectStoreIdentity.Hostname
	Name        string   // "Vault Provisioner"
	Members     []string // references UserIdentity.Username
}

// AccessPolicy tells which accounts can use a vault, IBM's name for a bucket.
// Accounts without a grant have no access.
type AccessPolicy struct {
	ObjectStore string // references ObjectStoreIdentity.Hostname
	Vault       string // "node-prod", unique on its store
	Grants      []AccessGrant
}

// AccessPermission is what a grant allows. It applies to a whole vault.
type AccessPermission string

// The permissions that a grant can give.
const (
	AccessReadWrite AccessPermission = "read_write"
	AccessReadOnly  AccessPermission = "read_only"
)

// AccessGrant gives an account access to a vault.
type AccessGrant struct {
	Account    string // the ServiceAccount.Name of an object store account
	Permission AccessPermission
}

// ValidateSecurity reports the first reference of env's security identities
// that names nothing in env, or a certificate that env's CA did not issue. In a Samba
// domain, which has no CA, a certificate can be its own issuer.
func ValidateSecurity(env *Environment) error {
	users, systems, machines, stores := map[string]bool{}, map[string]*SystemIdentity{}, map[string]Machine{}, map[string]bool{}
	sids := map[string]bool{}
	for _, u := range env.Users {
		users[u.Username] = true
		sids[u.SID] = true
	}
	// By the hostname of the system and the name of the software.
	services, applications := map[[2]string]bool{}, map[[2]string]bool{}
	for _, s := range env.Systems {
		systems[s.Hostname] = s
		for _, v := range s.Services {
			services[[2]string{s.Hostname, v.Name}] = true
		}
		for _, app := range s.Applications {
			applications[[2]string{s.Hostname, app.Name}] = true
		}
	}
	for _, m := range env.Machines() {
		machines[m.ID] = m
	}
	for _, o := range env.ObjectStores {
		stores[o.Hostname] = true
	}

	computers := map[string]bool{}
	if d := env.Directory; d != nil {
		sites := map[string]bool{}
		if env.Domain != nil {
			for _, name := range env.Domain.Sites {
				sites[name] = true
			}
		}
		for _, a := range d.ComputerAccounts {
			if systems[a.Hostname] == nil {
				return fmt.Errorf("computer account %q is of %q, which is no system", a.SAMAccountName, a.Hostname)
			}
			computers[a.SAMAccountName] = true
			sids[a.SID] = true
		}
		for _, dc := range d.DomainControllers {
			if s := systems[dc.Hostname]; s == nil || s.Role != RoleDC {
				return fmt.Errorf("domain controller %q is not a domain controller in the systems", dc.Hostname)
			}
			if !sites[dc.Site] {
				return fmt.Errorf("domain controller %q is in %q, which is no site of the domain", dc.Hostname, dc.Site)
			}
		}
		if d.CAHost != "" && systems[d.CAHost] == nil {
			return fmt.Errorf("the CA is on %q, which is no system", d.CAHost)
		}
	}

	domainAccounts, storeAccounts := map[string]bool{}, map[string]bool{}
	accountsOn := map[[2]string]bool{} // by the hostname of the store and the name
	for _, a := range env.ServiceAccounts {
		for _, host := range a.Hosts {
			if systems[host] == nil {
				return fmt.Errorf("service account %q is used on %q, which is no system", a.Name, host)
			}
			for _, name := range a.Services {
				if !services[[2]string{host, name}] {
					return fmt.Errorf("service account %q is of the service %q, which %q does not have", a.Name, name, host)
				}
			}
			for _, name := range a.Applications {
				if !applications[[2]string{host, name}] {
					return fmt.Errorf("service account %q is of the application %q, which %q does not have", a.Name, name, host)
				}
			}
		}
		if a.Owner != "" && !users[a.Owner] {
			return fmt.Errorf("service account %q belongs to %q, who is no user", a.Name, a.Owner)
		}
		switch a.Kind {
		case ServiceAccountDomainUser, ServiceAccountGroupManaged:
			domainAccounts[a.Name] = true
			sids[a.SID] = true
		case ServiceAccountObjectStore:
			if !stores[a.ObjectStore] {
				return fmt.Errorf("service account %q is on %q, which is no object store", a.Name, a.ObjectStore)
			}
			storeAccounts[a.Name] = true
			accountsOn[[2]string{a.ObjectStore, a.Name}] = true
		}
	}
	for _, g := range env.Groups {
		for _, sid := range g.MemberSIDs {
			if !sids[sid] {
				return fmt.Errorf("group %q has the member %q, which is no account", g.Name, sid)
			}
		}
	}
	holders := map[CredentialKind]map[string]bool{
		CredentialUserPassword:           users,
		CredentialComputerPassword:       computers,
		CredentialServiceAccountPassword: domainAccounts,
		CredentialAccessKey:              storeAccounts,
	}
	for _, c := range env.Credentials {
		// A kind this build does not know is one that a later one added.
		if accounts, known := holders[c.Kind]; known && !accounts[c.Account] {
			return fmt.Errorf("credential %q is of %q, which is no such account", c.ID, c.Account)
		}
	}

	for _, c := range env.Certificates {
		m, ok := machines[c.MachineID]
		if !ok {
			return fmt.Errorf("certificate %q is on %q, which is no machine", c.Cert.SerialNumber, c.MachineID)
		}
		host := "" // of a system: nothing else has software
		if system, ok := m.Identity.(*SystemIdentity); ok {
			host = system.Hostname
		}
		if c.Service != "" && !services[[2]string{host, c.Service}] {
			return fmt.Errorf("certificate %q is of the service %q, which %q does not have", c.Cert.SerialNumber, c.Service, c.MachineID)
		}
		if c.Application != "" && !applications[[2]string{host, c.Application}] {
			return fmt.Errorf("certificate %q is of the application %q, which %q does not have", c.Cert.SerialNumber, c.Application, c.MachineID)
		}
		if c.Owner != "" && !users[c.Owner] {
			return fmt.Errorf("certificate %q belongs to %q, who is no user", c.Cert.SerialNumber, c.Owner)
		}
		ownIssuer := env.Domain != nil && env.Domain.Type == DomainSamba && c.Cert.Issuer == c.Cert.SubjectCN
		if !ownIssuer && (env.Domain == nil || env.Domain.CA == nil || env.Domain.CA.CommonName != c.Cert.Issuer) {
			return fmt.Errorf("certificate %q is from %q, which is not the domain's CA", c.Cert.SerialNumber, c.Cert.Issuer)
		}
	}

	for _, r := range env.AccessRoles {
		if !stores[r.ObjectStore] {
			return fmt.Errorf("role %q is on %q, which is no object store", r.Name, r.ObjectStore)
		}
		for _, m := range r.Members {
			if !users[m] {
				return fmt.Errorf("role %q has the member %q, who is no user", r.Name, m)
			}
		}
	}
	for _, p := range env.AccessPolicies {
		if !stores[p.ObjectStore] {
			return fmt.Errorf("vault %q is on %q, which is no object store", p.Vault, p.ObjectStore)
		}
		for _, g := range p.Grants {
			if !accountsOn[[2]string{p.ObjectStore, g.Account}] {
				return fmt.Errorf("vault %q has a grant to %q, which has no account on %q", p.Vault, g.Account, p.ObjectStore)
			}
		}
	}
	return nil
}
