package catalog

import (
	"cmp"
	"fmt"
	"hash/fnv"
	"math/rand"
	"slices"
	"strings"
)

// The accounts that services run as. They are the same on every host, in a domain or not.
const (
	systemAccount  = "SYSTEM"
	localService   = "LOCAL SERVICE"
	networkService = "NETWORK SERVICE"
)

// administrator is the built-in administrator, whose programs all run elevated.
const administrator = "Administrator"

// anyService allows all of them where an account is named.
var anyService = []string{systemAccount, localService, networkService}

// account is a security principal as an event names it.
type account struct {
	sid, name, domain string
	// logonID is the session that Windows always gives the account, or empty for a user.
	logonID string
	// startName is the account in the configuration of a service.
	startName string
}

var serviceAccounts = map[string]account{
	systemAccount:  {"S-1-5-18", systemAccount, "NT AUTHORITY", "0x3e7", "LocalSystem"},
	localService:   {"S-1-5-19", localService, "NT AUTHORITY", "0x3e5", `NT AUTHORITY\LocalService`},
	networkService: {"S-1-5-20", networkService, "NT AUTHORITY", "0x3e4", `NT AUTHORITY\NetworkService`},
}

// String returns the account as DOMAIN\name.
func (a account) String() string { return a.domain + `\` + a.name }

// account returns the drawn name as an account, with sid when it is a user. A service
// account that is not in allowed becomes a user.
func (o *GenerateOpts) account(name, sid string, allowed ...string) account {
	if a, ok := serviceAccounts[name]; ok && slices.Contains(allowed, name) {
		return a
	}
	return account{sid: sid, name: o.userFor(name), domain: o.DomainName}
}

// userFor returns name, or a user in place of a service account. That takes no draw of
// its own, so that whatever is drawn next stays the same.
func (o *GenerateOpts) userFor(name string) string {
	if _, ok := serviceAccounts[name]; !ok {
		return name
	}
	names := o.Usernames
	if len(names) == 0 {
		names = fallbackUsernames.items
	}
	users := slices.DeleteFunc(slices.Clone(names), func(n string) bool { _, ok := serviceAccounts[n]; return ok })
	if len(users) == 0 {
		return administrator
	}
	return users[slices.Index(names, name)%len(users)]
}

// pickUser draws a user, never a service account.
func (o *GenerateOpts) pickUser(r *rand.Rand) string { return o.userFor(PickUsername(r, o.Usernames)) }

// pickQualified draws an account as DOMAIN\name.
func (o *GenerateOpts) pickQualified(r *rand.Rand, allowed ...string) string {
	return o.account(PickUsername(r, o.Usernames), "", allowed...).String()
}

// pickServiceStart draws the account that a service is set to run as.
func (o *GenerateOpts) pickServiceStart(r *rand.Rand) string {
	a := o.account(PickUsername(r, o.Usernames), "", anyService...)
	return cmp.Or(a.startName, a.String())
}

// computer is the host itself, as the subject of an audit event.
func (o *GenerateOpts) computer() account { return o.subject(systemAccount, "", systemAccount) }

// subject is account in the form that audit events give whoever acts: SYSTEM is there
// as the computer's own account.
func (o *GenerateOpts) subject(name, sid string, allowed ...string) account {
	a := o.account(name, sid, allowed...)
	if a.name == systemAccount {
		a.name, a.domain = o.Computer+"$", cmp.Or(o.Workgroup, o.DomainName)
	}
	return a
}

// domainSID is the SID of a domain. A host has one of its own for its local accounts.
func (o *GenerateOpts) domainSID(domain string) string {
	if domain == o.DomainName {
		return "S-1-5-21-0-0-0"
	}
	return "S-1-5-21-0-0-1"
}

// accountSID is the SID of an account or a group, which is always the same one. The
// built-in administrator ends in 500 everywhere, and the others in a number from 1000 on.
func (o *GenerateOpts) accountSID(domain, name string) string {
	id := uint32(500)
	if name != administrator {
		h := fnv.New32a()
		_, _ = h.Write([]byte(name)) // never fails
		id = 1000 + h.Sum32()%1000000
	}
	return fmt.Sprintf("%s-%d", o.domainSID(domain), id)
}

// userSID is the SID of the user that account makes of a drawn name.
func (o *GenerateOpts) userSID(name string) string {
	return o.accountSID(o.DomainName, o.userFor(name))
}

// subjectFields draws the subject of an audit event.
func subjectFields(r *rand.Rand, opts *GenerateOpts, allowed ...string) []EventDataField {
	name := PickUsername(r, opts.Usernames)
	return opts.subject(name, opts.userSID(name), allowed...).fields(RandomLogonID(r))
}

// fields returns a as the subject of an audit event, with logonID when it is a user.
func (a account) fields(logonID string) []EventDataField {
	return []EventDataField{
		{Name: "SubjectUserSid", Value: a.sid},
		{Name: "SubjectUserName", Value: a.name},
		{Name: "SubjectDomainName", Value: a.domain},
		{Name: "SubjectLogonId", Value: cmp.Or(a.logonID, logonID)},
	}
}

// dnsDomain is the DNS name of the host's domain.
func (o *GenerateOpts) dnsDomain() string {
	return cmp.Or(o.DNSDomain, strings.ToLower(o.DomainName))
}

// realm is the Kerberos realm of the host's domain.
func (o *GenerateOpts) realm() string { return strings.ToUpper(o.dnsDomain()) }

// under returns the distinguished name of rdn in the host's domain, or that of the
// domain itself when rdn is empty.
func (o *GenerateOpts) under(rdn string) string {
	dc := "DC=" + strings.ReplaceAll(o.dnsDomain(), ".", ",DC=")
	if rdn == "" {
		return dc
	}
	return rdn + "," + dc
}

// userDN is the distinguished name of a user of the host's domain.
func (o *GenerateOpts) userDN(user string) string {
	return o.under(fmt.Sprintf("CN=%s,CN=Users", user))
}

// siteName is the DNS name of a host in the host's domain. A host in none looks up those
// of somebody else's.
func (o *GenerateOpts) siteName(host string) string {
	if o.Workgroup != "" {
		return host + ".contoso.com"
	}
	return host + "." + o.dnsDomain()
}

// controlsDomain tells whether the host is a domain controller, whose local groups and
// accounts are those of the domain.
func (o *GenerateOpts) controlsDomain() bool { return o.Workgroup == "" && o.Role == RoleDC }

// localDomain is the domain of the host's local groups and accounts.
func (o *GenerateOpts) localDomain() string {
	if o.controlsDomain() {
		return o.DomainName
	}
	return o.Computer
}

// localMember is the name of a new member in the events of a local group. Only a domain
// controller gives a distinguished name.
func (o *GenerateOpts) localMember(user string) string {
	if o.controlsDomain() {
		return o.userDN(user)
	}
	return "-"
}

// principalName is the user principal name of a user who is made or changed on the host.
// Only a domain has them.
func (o *GenerateOpts) principalName(user string) string {
	if o.controlsDomain() {
		return user + "@" + o.dnsDomain()
	}
	return "-"
}
