package datagen

import (
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"sync"
	"unicode/utf16"
)

// Name pools — 50 first names and 50 surnames.
var (
	FirstNames = NewPool(
		"james", "mary", "john", "patricia", "robert",
		"jennifer", "michael", "linda", "david", "elizabeth",
		"william", "barbara", "richard", "susan", "joseph",
		"jessica", "thomas", "sarah", "christopher", "karen",
		"charles", "lisa", "daniel", "nancy", "matthew",
		"betty", "anthony", "margaret", "mark", "sandra",
		"steven", "ashley", "paul", "emily", "andrew",
		"donna", "joshua", "michelle", "kenneth", "carol",
		"kevin", "amanda", "brian", "melissa", "george",
		"deborah", "timothy", "stephanie", "ronald", "rebecca",
	)

	Surnames = NewPool(
		"smith", "johnson", "williams", "brown", "jones",
		"garcia", "miller", "davis", "rodriguez", "martinez",
		"hernandez", "lopez", "gonzalez", "wilson", "anderson",
		"thomas", "taylor", "moore", "jackson", "martin",
		"lee", "perez", "thompson", "white", "harris",
		"sanchez", "clark", "ramirez", "lewis", "robinson",
		"walker", "young", "allen", "king", "wright",
		"scott", "torres", "nguyen", "hill", "flores",
		"green", "adams", "nelson", "baker", "hall",
		"rivera", "campbell", "mitchell", "carter", "roberts",
	)

	Departments = NewPool(
		"Engineering", "Sales", "Marketing", "Finance", "HR",
		"IT", "Operations", "Legal", "Security", "Executive",
	)

	Titles = NewPool(
		"Junior Developer", "Senior Developer", "Staff Engineer",
		"Team Lead", "Manager", "Director", "VP",
		"Analyst", "Consultant", "Administrator",
		"Specialist", "Coordinator", "Architect",
	)
)

// UserIdentity represents a person with an account. Without a domain, UPN, SID, DN and
// GroupSIDs are empty.
type UserIdentity struct {
	FirstName   string
	LastName    string
	Username    string   // "jsmith", the sAMAccountName in a domain
	UPN         string   // "james.smith@contoso.com"
	DisplayName string   // "James Smith"
	Email       string   // "james.smith@contoso.com"
	SID         string   // "S-1-5-21-..."
	Department  string   // "Engineering"
	Title       string   // "Senior Developer"
	DN          string   // "CN=James Smith,OU=Engineering,DC=contoso,DC=com"
	GroupSIDs   []string // back-references to GroupIdentity.SID
}

// generateUserIdentity creates a random user identity within the given domain. It also
// returns the RID in the SID.
func generateUserIdentity(r *rand.Rand, domain *DomainIdentity, values userValues) (*UserIdentity, int, error) {
	if domain == nil {
		return nil, 0, fmt.Errorf("datagen: generateUserIdentity: domain must not be nil")
	}
	first := values[valueFirstName].random(r)
	last := values[valueSurname].random(r)

	username := strings.ToLower(string(first[0]) + last) // "jsmith"
	displayName := titleCase(first) + " " + titleCase(last)
	upn := strings.ToLower(first+"."+last) + "@" + domain.Name
	email := upn

	// Build DN
	dept := values[valueDepartment].random(r)
	parts := strings.Split(domain.Name, ".")
	dcParts := make([]string, len(parts))
	for i, p := range parts {
		dcParts[i] = "DC=" + p
	}
	dn := fmt.Sprintf("CN=%s,OU=%s,%s", displayName, dept, strings.Join(dcParts, ","))

	rid := r.Intn(endUserRID-firstUserRID) + firstUserRID // #nosec G404
	sid := fmt.Sprintf("%s-%d", domain.DomainSID, rid)

	title := values[valueTitle].random(r)

	return &UserIdentity{
		FirstName:   first,
		LastName:    last,
		Username:    username,
		UPN:         upn,
		DisplayName: displayName,
		Email:       email,
		SID:         sid,
		Department:  dept,
		Title:       title,
		DN:          dn,
	}, rid, nil
}

// maxUsernameLength is what Active Directory has for the sAMAccountName of a user.
const maxUsernameLength = 20

// maxDepartmentLength is what Active Directory has for the department of a user.
const maxDepartmentLength = 64

// checkLength says whether value fits into an attribute of Active Directory, which has
// its strings in UTF-16 and so counts a character outside of the first 65536 twice.
func checkLength(what, value string, most int) error {
	if n := len(utf16.Encode([]rune(value))); n > most {
		return fmt.Errorf("the %s %q has %d characters, and Active Directory takes up to %d", what, value, n, most)
	}
	return nil
}

// The RIDs that users draw from. Those of groups are among them.
const (
	firstUserRID = 1000
	endUserRID   = 51_000
)

// userRIDs are the RIDs from firstUserRID on that users can still get. For each one,
// next has itself while it is free, and otherwise one further on, which leads to the
// next free one. After the last RID comes the first.
type userRIDs struct {
	next []int
	free int
}

// newUserRIDs returns the RIDs below end, without those of groups.
func newUserRIDs(end int) *userRIDs {
	u := &userRIDs{next: make([]int, end-firstUserRID)}
	u.free = len(u.next)
	for i := range u.next {
		u.next[i] = i
	}
	for rid := range groupRIDs() {
		if rid >= firstUserRID && rid < end {
			u.take(rid)
		}
	}
	return u
}

// MaxUsers returns how many users an environment can have.
var MaxUsers = sync.OnceValue(func() int { return newUserRIDs(firstNewRID).free })

// take returns rid if it is free, or else the next one that is, which is then no
// longer free. There has to be one.
func (u *userRIDs) take(rid int) int {
	i := rid - firstUserRID
	for u.next[i] != i {
		u.next[i] = u.next[u.next[i]] // so that the next search is shorter
		i = u.next[i]
	}
	u.next[i] = (i + 1) % len(u.next)
	u.free--
	return i + firstUserRID
}

// generateUsers produces a deterministic set of users from a seed.
//
// When two generated users would share a sAMAccountName (Username), the
// second and subsequent collisions get a numeric suffix that propagates
// through every dependent field — Username, UPN, Email, DisplayName, and
// the CN component of DN — so the returned UserIdentity stays internally
// consistent. In real AD, sAMAccountName, UPN, and mail must all be unique;
// the suffix scheme mirrors that.
//
// A Username that gets too long with its suffix is shortened in front of it. When that
// one is taken, the user gets the next suffix. This comes last, so it changes no
// Username that fits.
//
// A user whose SID another user or a group has gets the next free one. It is an error
// when there are more users than SIDs.
func generateUsers(seed int64, count int, domain *DomainIdentity, values userValues) ([]*UserIdentity, error) {
	r := rand.New(rand.NewSource(seed)) // #nosec G404
	users := make([]*UserIdentity, count)
	seen := make(map[string]int) // the last suffix of each Username without one
	taken := make(map[string]bool, count)
	var long []*UserIdentity
	rids := newUserRIDs(endUserRID)
	if count > rids.free {
		rids = newUserRIDs(firstNewRID) // where the RIDs of machines start
	}
	if count > rids.free {
		return nil, fmt.Errorf("datagen: generateUsers: a domain has SIDs for %d users, not for %d", rids.free, count)
	}
	for i := range users {
		u, drawn, err := generateUserIdentity(r, domain, values)
		if err != nil {
			return nil, err
		}
		// Drawing another one would change every user after this one.
		if rid := rids.take(drawn); rid != drawn {
			u.SID = fmt.Sprintf("%s-%d", domain.DomainSID, rid)
		}
		users[i] = u
		next := seen[u.Username] + 1
		if next > 1 && len(u.Username)+len(strconv.Itoa(next)) > maxUsernameLength {
			long = append(long, u)
			continue
		}
		seen[u.Username] = next
		if next > 1 {
			disambiguateUser(u, next)
		}
		taken[u.Username] = true
	}
	for _, u := range long {
		name := u.Username
		seen[name]++
		for taken[numberedUsername(name, seen[name])] {
			seen[name]++
		}
		disambiguateUser(u, seen[name])
		taken[u.Username] = true
	}
	return users, nil
}

// numberedUsername returns name with a number behind it, and without as much of its end
// as it takes to stay within maxUsernameLength.
func numberedUsername(name string, number int) string {
	digits := strconv.Itoa(number)
	return name[:min(len(name), maxUsernameLength-len(digits))] + digits
}

// disambiguateUser appends a numeric suffix to all identifier-bearing fields
// of u so the user remains internally consistent after a Username collision.
// suffix is the duplicate index (>= 2 by construction in generateUsers).
func disambiguateUser(u *UserIdentity, suffix int) {
	u.Username = numberedUsername(u.Username, suffix)
	// UPN and Email share the local@domain shape; rebuild the local part.
	if at := strings.IndexByte(u.UPN, '@'); at != -1 {
		u.UPN = fmt.Sprintf("%s%d%s", u.UPN[:at], suffix, u.UPN[at:])
	}
	if at := strings.IndexByte(u.Email, '@'); at != -1 {
		u.Email = fmt.Sprintf("%s%d%s", u.Email[:at], suffix, u.Email[at:])
	}
	// DisplayName + DN's CN component get a "(N)" qualifier — keeps the DN
	// human-readable while ensuring the CN is distinct.
	u.DisplayName = fmt.Sprintf("%s (%d)", u.DisplayName, suffix)
	if strings.HasPrefix(u.DN, "CN=") {
		if comma := strings.IndexByte(u.DN, ','); comma != -1 {
			u.DN = fmt.Sprintf("CN=%s,%s", u.DisplayName, u.DN[comma+1:])
		}
	}
}

// titleCase capitalizes the first letter of a string.
func titleCase(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
