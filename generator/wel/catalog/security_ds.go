package catalog

import (
	"fmt"
	"math/rand"
	"strings"
)

func init() {
	registerSecurity(
		EventDefinition{EventID: 4662, Task: taskDSAccess, MinRole: RoleDC, Generate: generateDSObjectOperation},
		EventDefinition{EventID: 5136, Task: taskDSChanges, MinRole: RoleDC, Generate: generateDSObjectModified},
		EventDefinition{EventID: 5137, Task: taskDSChanges, MinRole: RoleDC, Generate: generateDSObjectCreated},
		EventDefinition{EventID: 5139, Task: taskDSChanges, MinRole: RoleDC, Generate: generateDSObjectMoved},
		EventDefinition{EventID: 5141, Task: taskDSChanges, MinRole: RoleDC, Generate: generateDSObjectDeleted},
	)
}

// adClasses has the GUID of each class of object in the schema:
// https://learn.microsoft.com/en-us/windows/win32/adschema/c-user
var adClasses = map[string]string{
	"user":                 "{bf967aba-0de6-11d0-a285-00aa003049e2}",
	"computer":             "{bf967a86-0de6-11d0-a285-00aa003049e2}",
	"group":                "{bf967a9c-0de6-11d0-a285-00aa003049e2}",
	"organizationalUnit":   "{bf967aa5-0de6-11d0-a285-00aa003049e2}",
	"groupPolicyContainer": "{f30e3bc2-9ff0-11d1-b603-0000f80367c1}",
	"nTDSDSA":              "{f0f8ffab-1191-11d0-a060-00aa006c33ed}",
}

// adAttribute is a value that somebody gives an attribute of an object.
type adAttribute struct{ name, syntax, value string }

// The syntax of an attribute, from its page in the schema:
// https://learn.microsoft.com/en-us/windows/win32/adschema/a-useraccountcontrol
const (
	syntaxDN           = "2.5.5.1"
	syntaxInteger      = "2.5.5.9"
	syntaxUnicode      = "2.5.5.12"
	syntaxLargeInteger = "2.5.5.16"
)

// adObject is an object of the host's domain.
type adObject struct {
	dn, class  string
	attributes []adAttribute // that somebody may change
}

// everydayObjects are objects that administrators make, move and delete.
func everydayObjects(opts *GenerateOpts) []adObject {
	return []adObject{
		{opts.under("CN=John Smith,OU=Users"), "user", []adAttribute{
			{"userAccountControl", syntaxInteger, "512"},
			{"displayName", syntaxUnicode, "John Smith"},
			{"pwdLastSet", syntaxLargeInteger, "0"},
			{"lockoutTime", syntaxLargeInteger, "0"},
		}},
		{opts.under("CN=Server01,OU=Servers"), "computer", []adAttribute{
			{"dNSHostName", syntaxUnicode, "server01." + opts.dnsDomain()},
			{"servicePrincipalName", syntaxUnicode, "HOST/server01." + opts.dnsDomain()},
			{"msDS-AllowedToDelegateTo", syntaxUnicode, "cifs/server02." + opts.dnsDomain()},
		}},
		{opts.under("CN=Sales,OU=Groups"), "group", []adAttribute{
			{"member", syntaxDN, opts.under("CN=John Smith,OU=Users")},
			{"description", syntaxUnicode, "Everyone in sales"},
		}},
	}
}

// allObjects adds those that a domain has from the start.
func allObjects(opts *GenerateOpts) []adObject {
	return append(everydayObjects(opts),
		adObject{opts.under("CN=Domain Admins,CN=Users"), "group", []adAttribute{
			{"member", syntaxDN, opts.under("CN=John Smith,OU=Users")},
		}},
		adObject{opts.under("OU=Servers"), "organizationalUnit", []adAttribute{
			{"description", syntaxUnicode, "Member servers"},
		}},
		// The GUID is that of the Default Domain Policy in every domain.
		adObject{opts.under("CN={31B2F340-016D-11D2-945F-00C04FB984F9},CN=Policies,CN=System"), "groupPolicyContainer", []adAttribute{
			{"displayName", syntaxUnicode, "Default Domain Policy"},
		}},
		adObject{opts.under("CN=NTDS Settings,CN=" + opts.Computer + ",CN=Servers,CN=Default-First-Site-Name,CN=Sites,CN=Configuration"), "nTDSDSA", []adAttribute{
			{"options", syntaxInteger, "1"},
		}},
	)
}

func pickObject(r *rand.Rand, from []adObject) adObject { return from[r.Intn(len(from))] } // #nosec G404

// objectAccess has ways to access an object of the directory, each with one right.
var objectAccess = []access{{rightDelete}, {rightReadControl}, {rightWriteDAC}, {rightWriteProperty}, {rightControlAccess}}

func generateDSObjectOperation(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	class := adClasses[pickObject(r, allObjects(opts)).class]
	used := pickAccess(r, objectAccess)
	// Windows writes the class and the object as GUIDs, which the Event Viewer resolves.
	data := append(subjectFields(r, opts, systemAccount),
		EventDataField{Name: "ObjectServer", Value: "DS"},
		EventDataField{Name: "ObjectType", Value: "%" + class},
		EventDataField{Name: "ObjectName", Value: "%" + RandomGUID(r)},
		EventDataField{Name: "OperationType", Value: "Object Access"},
		EventDataField{Name: "HandleId", Value: "0x0"},
		EventDataField{Name: "AccessList", Value: used.list()},
		EventDataField{Name: "AccessMask", Value: used.mask()},
		EventDataField{Name: "Properties", Value: used[0].code + "\n\t" + class + "\n"},
		EventDataField{Name: "AdditionalInfo", Value: "-"},
		EventDataField{Name: "AdditionalInfo2", Value: ""},
	)
	msg := fmt.Sprintf("An operation was performed on an object.\n\nSubject:\n\tAccount Name:\t\t%s\n\nObject:\n\tObject Type:\t\t%s\n\tObject Name:\t\t%s",
		data[1].Value, fieldValue(data, "ObjectType"), fieldValue(data, "ObjectName"))
	return data, msg
}

// changeFields are the fields that every event about a changed object starts with.
func changeFields(r *rand.Rand, opts *GenerateOpts) []EventDataField {
	data := []EventDataField{
		{Name: "OpCorrelationID", Value: RandomGUID(r)},
		{Name: "AppCorrelationID", Value: "-"},
	}
	data = append(data, subjectFields(r, opts, systemAccount)...)
	return append(data,
		EventDataField{Name: "DSName", Value: opts.dnsDomain()},
		EventDataField{Name: "DSType", Value: "%%14676"},
	)
}

func changeMessage(text string, data []EventDataField, object string) string {
	return fmt.Sprintf("A directory service object was %s.\n\nSubject:\n\tAccount Name:\t\t%s\n\nObject:\n%s\n\tClass:\t%s",
		text, fieldValue(data, "SubjectUserName"), object, fieldValue(data, "ObjectClass"))
}

func generateDSObjectModified(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	obj := pickObject(r, allObjects(opts))
	attr := obj.attributes[r.Intn(len(obj.attributes))] // #nosec G404
	data := append(changeFields(r, opts),
		EventDataField{Name: "ObjectDN", Value: obj.dn},
		EventDataField{Name: "ObjectGUID", Value: RandomGUID(r)},
		EventDataField{Name: "ObjectClass", Value: obj.class},
		EventDataField{Name: "AttributeLDAPDisplayName", Value: attr.name},
		EventDataField{Name: "AttributeSyntaxOID", Value: attr.syntax},
		EventDataField{Name: "AttributeValue", Value: attr.value},
		EventDataField{Name: "OperationType", Value: "%%14674"}, // value added
	)
	return data, changeMessage("modified", data, "\tDN:\t"+obj.dn) + "\n\nAttribute:\n\tLDAP Display Name:\t" + attr.name
}

func generateDSObjectCreated(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	obj := pickObject(r, everydayObjects(opts))
	data := append(changeFields(r, opts),
		EventDataField{Name: "ObjectDN", Value: obj.dn},
		EventDataField{Name: "ObjectGUID", Value: RandomGUID(r)},
		EventDataField{Name: "ObjectClass", Value: obj.class},
	)
	return data, changeMessage("created", data, "\tDN:\t"+obj.dn)
}

func generateDSObjectMoved(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	obj := pickObject(r, everydayObjects(opts))
	rdn, _, _ := strings.Cut(obj.dn, ",")
	newDN := opts.under(rdn + ",OU=Moved")
	data := append(changeFields(r, opts),
		EventDataField{Name: "OldObjectDN", Value: obj.dn},
		EventDataField{Name: "NewObjectDN", Value: newDN},
		EventDataField{Name: "ObjectGUID", Value: RandomGUID(r)},
		EventDataField{Name: "ObjectClass", Value: obj.class},
	)
	return data, changeMessage("moved", data, "\tOld DN:\t"+obj.dn+"\n\tNew DN:\t"+newDN)
}

func generateDSObjectDeleted(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string) {
	obj := pickObject(r, everydayObjects(opts))
	data := append(changeFields(r, opts),
		EventDataField{Name: "ObjectDN", Value: obj.dn},
		EventDataField{Name: "ObjectGUID", Value: RandomGUID(r)},
		EventDataField{Name: "ObjectClass", Value: obj.class},
		EventDataField{Name: "TreeDelete", Value: "%%14679"}, // no
	)
	return data, changeMessage("deleted", data, "\tDN:\t"+obj.dn)
}
