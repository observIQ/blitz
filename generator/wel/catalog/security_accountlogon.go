package catalog

import (
	"encoding/base64"
	"fmt"
	"math/rand"
	"strings"
)

func init() {
	registerSecurity(
		// Since the update of January 2025, Windows Server 2016 and later write version 2
		// of 4768 and 4769.
		EventDefinition{EventID: 4768, Version: 2, Task: taskKerberosAuth, MinRole: RoleDC, Failed: statusFailed, Generate: generateKerberosTGTRequested},
		EventDefinition{EventID: 4769, Version: 2, Task: taskKerberosTicket, MinRole: RoleDC, Failed: statusFailed, Generate: generateKerberosServiceTicket},
		EventDefinition{EventID: 4770, Task: taskKerberosTicket, MinRole: RoleDC, Generate: generateKerberosTicketRenewed},
		EventDefinition{EventID: 4771, Task: taskKerberosAuth, MinRole: RoleDC, Keywords: keywordsAuditFailure, Generate: generateKerberosPreAuthFailed},
		EventDefinition{EventID: 4776, Task: taskCredentialValidation, Failed: statusFailed, Generate: generateNTLMCredentialValidation},
	)
}

// What accounts, services and domain controllers support, and what a client offers, are
// the values of Microsoft's examples of 4768 and 4769.
const (
	accountEncryption = "0x27 (DES, RC4, AES-Sk)"
	serviceEncryption = "0x1F (DES, RC4, AES128-SHA96, AES256-SHA96)"
	availableKeys     = "AES-SHA1, RC4"
	clientEncryption  = "\n\t\tAES256-CTS-HMAC-SHA1-96\n\t\tAES128-CTS-HMAC-SHA1-96\n\t\tRC4-HMAC-NT\n\t\tRC4-HMAC-NT-EXP\n\t\tRC4-HMAC-OLD-EXP"

	// preAuthTimestamp is the pre-authentication of a logon with a password.
	preAuthTimestamp = "2"
	// optionRenew is the ticket option of a renewal.
	optionRenew = "0x2"
)

// randomTicketHash draws the hash of a Kerberos ticket.
func randomTicketHash(r *rand.Rand) string {
	hash := make([]byte, 32)
	_, _ = r.Read(hash) // never fails, #nosec G404
	return base64.StdEncoding.EncodeToString(hash)
}

// statusFailed reports whether the status in an event is the code of a failure.
func statusFailed(data []EventDataField) bool {
	status := fieldValue(data, "Status")
	return status != "" && status != "0x0"
}

// krbtgtSID is the SID of the account that ticket-granting tickets are for.
const krbtgtSID = "S-1-5-21-0-0-0-502"

// optionsForwarded are the ticket options of a user who asks for a ticket-granting ticket
// that another host can use. That takes one that the user already has.
const optionsForwarded = "0x60810010"

// ownTicketOptions draws the options of a user who has no ticket yet.
func ownTicketOptions(r *rand.Rand) string {
	return chooseIf(r, KerberosTicketOptions, false, optionsForwarded)
}

// drawTicket draws a ticket-granting ticket from before the log begins.
func (o *GenerateOpts) drawTicket(r *rand.Rand) ticket {
	return ticket{
		hash: randomTicketHash(r), user: o.pickUser(r), address: "::ffff:" + PickIP(r, o.IPs),
		encryption: RandomTicketEncryptionType(r),
	}
}

// pickTicket returns a ticket-granting ticket of a user, which a 4768 gave out when there is
// such a one. Microsoft's pages on 4768 and 4769 say to compare the hash of it.
func (o *GenerateOpts) pickTicket(r *rand.Rand) ticket {
	if o.State != nil {
		if t, ok := o.State.pickTicket(); ok {
			return t
		}
	}
	return o.drawTicket(r)
}

func generateKerberosTGTRequested(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	t := opts.drawTicket(r)
	if opts.State != nil {
		opts.State.addTicket(t)
	}
	user, encryption := t.user, t.encryption
	data := []EventDataField{
		{Name: "TargetUserName", Value: user},
		{Name: "TargetDomainName", Value: opts.realm()},
		{Name: "TargetSid", Value: opts.userSID(user)},
		{Name: "ServiceName", Value: "krbtgt"},
		{Name: "ServiceSid", Value: krbtgtSID},
		{Name: "TicketOptions", Value: ownTicketOptions(r)},
		{Name: "Status", Value: "0x0"},
		{Name: "TicketEncryptionType", Value: encryption},
		{Name: "PreAuthType", Value: preAuthTimestamp},
		{Name: "IpAddress", Value: t.address},
		{Name: "IpPort", Value: RandomPort(r)},
		{Name: "CertIssuerName", Value: ""},
		{Name: "CertSerialNumber", Value: ""},
		{Name: "CertThumbprint", Value: ""},
		{Name: "ResponseTicket", Value: t.hash},
		{Name: "AccountSupportedEncryptionTypes", Value: accountEncryption},
		{Name: "AccountAvailableKeys", Value: availableKeys},
		{Name: "ServiceSupportedEncryptionTypes", Value: serviceEncryption},
		{Name: "ServiceAvailableKeys", Value: availableKeys},
		{Name: "DCSupportedEncryptionTypes", Value: serviceEncryption},
		{Name: "DCAvailableKeys", Value: availableKeys},
		{Name: "ClientAdvertizedEncryptionTypes", Value: clientEncryption},
		{Name: "SessionKeyEncryptionType", Value: encryption},
		{Name: "PreAuthEncryptionType", Value: encryption},
	}
	msg := fmt.Sprintf("A Kerberos authentication ticket (TGT) was requested.\n\nAccount Information:\n\tAccount Name:\t\t%s\n\tSupplied Realm Name:\t%s",
		user, opts.realm())
	return data, msg
}

func generateKerberosServiceTicket(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	t := opts.pickTicket(r)
	hosts := make([]string, 5)
	for i := range hosts {
		hosts[i] = PickHostname(r, opts.Hostnames)
	}
	// The ticket is for the account of the service, which is that of its computer.
	host, _, _ := strings.Cut(hosts[r.Intn(len(hosts))], ".") // #nosec G404
	svc := strings.ToUpper(host) + "$"
	sid, options := opts.accountSID(opts.DomainName, svc), RandomTicketOptions(r)
	if options == optionsForwarded { // a ticket-granting ticket for another host to use
		svc, sid = "krbtgt", krbtgtSID
	}
	encryption := RandomTicketEncryptionType(r)
	data := []EventDataField{
		{Name: "TargetUserName", Value: t.user + "@" + opts.realm()},
		{Name: "TargetDomainName", Value: opts.realm()},
		{Name: "ServiceName", Value: svc},
		{Name: "ServiceSid", Value: sid},
		{Name: "TicketOptions", Value: options},
		{Name: "TicketEncryptionType", Value: encryption},
		{Name: "IpAddress", Value: t.address},
		{Name: "IpPort", Value: RandomPort(r)},
		{Name: "Status", Value: "0x0"},
		{Name: "LogonGuid", Value: RandomGUID(r)},
		{Name: "TransmittedServices", Value: "-"},
		{Name: "RequestTicketHash", Value: t.hash},
		{Name: "ResponseTicketHash", Value: randomTicketHash(r)},
		{Name: "AccountSupportedEncryptionTypes", Value: "N/A"},
		{Name: "AccountAvailableKeys", Value: "N/A"},
		{Name: "ServiceSupportedEncryptionTypes", Value: serviceEncryption},
		{Name: "ServiceAvailableKeys", Value: availableKeys},
		{Name: "DCSupportedEncryptionTypes", Value: serviceEncryption},
		{Name: "DCAvailableKeys", Value: availableKeys},
		{Name: "ClientAdvertizedEncryptionTypes", Value: clientEncryption},
		{Name: "SessionKeyEncryptionType", Value: encryption},
	}
	msg := fmt.Sprintf("A Kerberos service ticket was requested.\n\nAccount:\n\tAccount Name:\t\t%s\n\nService:\n\tService Name:\t\t%s",
		data[0].Value, svc)
	return data, msg
}

func generateKerberosTicketRenewed(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	t := opts.pickTicket(r)
	data := []EventDataField{
		{Name: "TargetUserName", Value: t.user + "@" + opts.realm()},
		{Name: "TargetDomainName", Value: opts.realm()},
		{Name: "ServiceName", Value: "krbtgt"},
		{Name: "ServiceSid", Value: krbtgtSID},
		{Name: "TicketOptions", Value: optionRenew},
		{Name: "TicketEncryptionType", Value: t.encryption},
		{Name: "IpAddress", Value: t.address},
		{Name: "IpPort", Value: RandomPort(r)},
	}
	msg := fmt.Sprintf("A Kerberos service ticket was renewed.\n\nAccount:\n\tAccount Name:\t\t%s",
		data[0].Value)
	return data, msg
}

func generateKerberosPreAuthFailed(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	user := opts.pickUser(r)
	status := RandomKerberosStatus(r)
	data := []EventDataField{
		{Name: "TargetUserName", Value: user},
		{Name: "TargetSid", Value: opts.userSID(user)},
		{Name: "ServiceName", Value: "krbtgt/" + opts.realm()},
		{Name: "TicketOptions", Value: ownTicketOptions(r)},
		{Name: "Status", Value: status},
		{Name: "PreAuthType", Value: preAuthTimestamp},
		{Name: "IpAddress", Value: fmt.Sprintf("::ffff:%s", PickIP(r, opts.IPs))},
		{Name: "IpPort", Value: RandomPort(r)},
		{Name: "CertIssuerName", Value: ""},
		{Name: "CertSerialNumber", Value: ""},
		{Name: "CertThumbprint", Value: ""},
	}
	msg := fmt.Sprintf("Kerberos pre-authentication failed.\n\nAccount:\n\tAccount Name:\t\t%s\n\nFailure Code:\t%s",
		user, status)
	return data, msg
}

func generateNTLMCredentialValidation(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	user := opts.pickUser(r)
	host := PickHostname(r, opts.Hostnames)
	statuses := []string{"0x0", "0xc000006d", "0xc000006a"}
	status := statuses[r.Intn(len(statuses))] // #nosec G404
	data := []EventDataField{
		{Name: "PackageName", Value: "MICROSOFT_AUTHENTICATION_PACKAGE_V1_0"},
		{Name: "TargetUserName", Value: user},
		{Name: "Workstation", Value: host},
		{Name: "Status", Value: status},
	}
	msg := fmt.Sprintf("The computer attempted to validate the credentials for an account.\n\nLogon Account:\t%s\nSource Workstation:\t%s\nError Code:\t%s",
		user, host, status)
	return data, msg
}
