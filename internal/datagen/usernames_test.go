package datagen

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/scaletest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNamePools(t *testing.T) {
	if FirstNames.Len() < 50 {
		t.Errorf("FirstNames has %d items, want at least 50", FirstNames.Len())
	}
	if Surnames.Len() < 50 {
		t.Errorf("Surnames has %d items, want at least 50", Surnames.Len())
	}
}

func TestDepartmentPool(t *testing.T) {
	if Departments.Len() < 8 {
		t.Errorf("Departments has %d items, want at least 8", Departments.Len())
	}
}

func TestTitlePool(t *testing.T) {
	if Titles.Len() < 5 {
		t.Errorf("Titles has %d items, want at least 5", Titles.Len())
	}
}

// GenerateUserIdentity draws from the built-in values, and leaves out the RID.
func GenerateUserIdentity(r *rand.Rand, domain *DomainIdentity) (*UserIdentity, error) {
	u, _, err := generateUserIdentity(r, domain, builtInUserValues())
	return u, err
}

func TestGenerateUserIdentity(t *testing.T) {
	r := rand.New(rand.NewSource(42))
	domain := GenerateDomainIdentity(42, "contoso.com", time.Now())

	t.Run("basic fields populated", func(t *testing.T) {
		user, err := GenerateUserIdentity(r, domain)
		if err != nil {
			t.Fatalf("GenerateUserIdentity: %v", err)
		}
		if user.FirstName == "" {
			t.Error("FirstName should not be empty")
		}
		if user.LastName == "" {
			t.Error("LastName should not be empty")
		}
		if user.Username == "" {
			t.Error("Username should not be empty")
		}
		if !strings.HasSuffix(user.UPN, "@contoso.com") {
			t.Errorf("UPN %q should end with '@contoso.com'", user.UPN)
		}
		if !strings.HasSuffix(user.Email, "@contoso.com") {
			t.Errorf("Email %q should end with '@contoso.com'", user.Email)
		}
	})

	t.Run("display name is title case", func(t *testing.T) {
		user, err := GenerateUserIdentity(r, domain)
		if err != nil {
			t.Fatalf("GenerateUserIdentity: %v", err)
		}
		parts := strings.Split(user.DisplayName, " ")
		if len(parts) != 2 {
			t.Errorf("DisplayName %q should be 'First Last'", user.DisplayName)
		}
	})

	t.Run("SID format", func(t *testing.T) {
		user, err := GenerateUserIdentity(r, domain)
		if err != nil {
			t.Fatalf("GenerateUserIdentity: %v", err)
		}
		if !strings.HasPrefix(user.SID, domain.DomainSID+"-") {
			t.Errorf("user SID %q should start with domain SID %q", user.SID, domain.DomainSID)
		}
	})

	t.Run("has department and title", func(t *testing.T) {
		user, err := GenerateUserIdentity(r, domain)
		if err != nil {
			t.Fatalf("GenerateUserIdentity: %v", err)
		}
		if user.Department == "" {
			t.Error("Department should not be empty")
		}
		if user.Title == "" {
			t.Error("Title should not be empty")
		}
	})

	t.Run("DN format", func(t *testing.T) {
		user, err := GenerateUserIdentity(r, domain)
		if err != nil {
			t.Fatalf("GenerateUserIdentity: %v", err)
		}
		if !strings.HasPrefix(user.DN, "CN=") {
			t.Errorf("DN %q should start with 'CN='", user.DN)
		}
		if !strings.Contains(user.DN, "DC=contoso") {
			t.Errorf("DN %q should contain 'DC=contoso'", user.DN)
		}
	})

	t.Run("deterministic", func(t *testing.T) {
		r1 := rand.New(rand.NewSource(99))
		r2 := rand.New(rand.NewSource(99))
		u1, err := GenerateUserIdentity(r1, domain)
		if err != nil {
			t.Fatalf("GenerateUserIdentity: %v", err)
		}
		u2, err := GenerateUserIdentity(r2, domain)
		if err != nil {
			t.Fatalf("GenerateUserIdentity: %v", err)
		}
		if u1.Username != u2.Username {
			t.Errorf("same seed should produce same username: %q vs %q", u1.Username, u2.Username)
		}
	})
}

// GenerateUsers draws from the built-in values.
func GenerateUsers(seed int64, count int, domain *DomainIdentity) ([]*UserIdentity, error) {
	return generateUsers(seed, count, domain, builtInUserValues())
}

func TestGenerateUsers(t *testing.T) {
	domain := GenerateDomainIdentity(42, "contoso.com", time.Now())
	users, err := GenerateUsers(42, 20, domain)
	if err != nil {
		t.Fatalf("GenerateUsers: %v", err)
	}
	if len(users) != 20 {
		t.Errorf("expected 20 users, got %d", len(users))
	}

	// Check uniqueness of usernames
	seen := make(map[string]bool)
	for _, u := range users {
		if seen[u.Username] {
			t.Errorf("duplicate username %q", u.Username)
		}
		seen[u.Username] = true
	}
}

func TestGenerateUsersInternalConsistency(t *testing.T) {
	// With a small name pool relative to count, duplicate usernames are
	// highly likely. After disambiguation, every user's Username, UPN,
	// Email, DisplayName, and DN must be self-consistent: the numeric
	// suffix on Username must show up in UPN/Email local-parts, and
	// DisplayName must match the CN portion of DN.
	domain := GenerateDomainIdentity(42, "contoso.com", time.Now())
	users, err := GenerateUsers(42, 200, domain)
	if err != nil {
		t.Fatalf("GenerateUsers: %v", err)
	}

	upns := make(map[string]bool)
	emails := make(map[string]bool)
	dns := make(map[string]bool)
	for _, u := range users {
		// UPN and Email must mirror Username's local-part transformation.
		// Username is first[0]+last; UPN/Email local-part is first.last —
		// but both share the suffix when one is added.
		hasSuffix := false
		for _, ch := range u.Username {
			if ch >= '0' && ch <= '9' {
				hasSuffix = true
				break
			}
		}
		if hasSuffix {
			// UPN/Email local part must contain a digit too.
			at := strings.IndexByte(u.UPN, '@')
			if at == -1 {
				t.Errorf("user %s: UPN %q has no @", u.Username, u.UPN)
				continue
			}
			localPart := u.UPN[:at]
			localHasDigit := false
			for _, ch := range localPart {
				if ch >= '0' && ch <= '9' {
					localHasDigit = true
					break
				}
			}
			if !localHasDigit {
				t.Errorf("user %s has suffixed Username but UPN %q does not have a numeric suffix in local-part", u.Username, u.UPN)
			}
			// DisplayName must contain the suffix qualifier in parentheses.
			if !strings.Contains(u.DisplayName, "(") {
				t.Errorf("user %s has suffixed Username but DisplayName %q has no qualifier", u.Username, u.DisplayName)
			}
		}

		// Uniqueness across all identifying fields.
		if upns[u.UPN] {
			t.Errorf("duplicate UPN %q", u.UPN)
		}
		upns[u.UPN] = true
		if emails[u.Email] {
			t.Errorf("duplicate Email %q", u.Email)
		}
		emails[u.Email] = true
		if dns[u.DN] {
			t.Errorf("duplicate DN %q", u.DN)
		}
		dns[u.DN] = true

		// DN's CN must reflect DisplayName.
		if strings.HasPrefix(u.DN, "CN=") {
			rest := u.DN[3:]
			comma := strings.IndexByte(rest, ',')
			if comma == -1 {
				t.Errorf("user %s: DN %q has no comma after CN=", u.Username, u.DN)
				continue
			}
			cn := rest[:comma]
			if cn != u.DisplayName {
				t.Errorf("user %s: DN CN=%q does not match DisplayName %q", u.Username, cn, u.DisplayName)
			}
		}
	}
}

// A SID belongs to one user or group. Resolving a repeat must draw nothing, so only the
// SID of the later user moves.
func TestUserSIDsAreUnique(t *testing.T) {
	t.Parallel()
	resolved := 0
	check := func(seed int64, count int) {
		domain := GenerateDomainIdentity(seed, "contoso.com", fixedNow)
		users, err := GenerateUsers(seed, count, domain)
		require.NoError(t, err)
		groups, err := GenerateGroups(seed, MaxGroupCount, 0, domain, users)
		require.NoError(t, err)
		taken := map[string]bool{}
		for _, g := range groups {
			require.False(t, taken[g.SID], g.Name)
			taken[g.SID] = true
		}
		r := rand.New(rand.NewSource(seed)) // #nosec G404 -- test
		for _, u := range users {
			drawn, err := GenerateUserIdentity(r, domain)
			require.NoError(t, err)
			require.Equal(t, []string{drawn.FirstName, drawn.LastName, drawn.Department, drawn.Title}, []string{u.FirstName, u.LastName, u.Department, u.Title})
			if taken[drawn.SID] {
				resolved++
			} else {
				require.Equal(t, drawn.SID, u.SID, "a SID that is free stays")
			}
			require.False(t, taken[u.SID], "seed %d: %s has the SID %s of another", seed, u.Username, u.SID)
			taken[u.SID] = true
			rid, err := strconv.Atoi(strings.TrimPrefix(u.SID, domain.DomainSID+"-"))
			require.NoError(t, err)
			require.GreaterOrEqual(t, rid, 1000)
			require.Less(t, rid, 51000)
		}
	}
	for seed := range int64(20) {
		check(seed, 3000)
	}
	require.Positive(t, resolved)
	check(1, 49_990) // all there are, besides those of the groups
}

// Which RID a user gets is part of what a seed gives.
func TestUsersOfALargeDomainKeepTheirSIDs(t *testing.T) {
	t.Parallel()
	for count, want := range map[int]string{
		49_990: "0a34e0fa8d30bd8781b847e87256689e8bed010096431dcd19fa626c0d4d0d5e",
		60_000: "248e3208e9e79d9233b1d6dec4835f91f0ba5cb825c955a533f44638ced9bad8",
		98_990: "ee95feca1ebbd563af63040c430cd318d528746e9256c5fcc2e44feeb50589bb",
	} {
		h := sha256.New()
		for seed := range int64(3) {
			users, err := GenerateUsers(seed, count, GenerateDomainIdentity(seed, "contoso.com", fixedNow))
			require.NoError(t, err)
			for _, u := range users {
				_, _ = fmt.Fprintln(h, u.Username, u.SID)
			}
		}
		assert.Equal(t, want, hex.EncodeToString(h.Sum(nil)), "%d users", count)
	}
}

// Finding a free RID must not take longer the more of them are gone. The larger number
// takes nearly all of them.
func TestLargeDomainsTakeTimeInProportion(t *testing.T) {
	domain := GenerateDomainIdentity(1, "contoso.com", fixedNow)
	scaletest.RequireLinear(t, 24_747, func(users int) func() {
		return func() {
			_, err := GenerateUsers(1, users, domain)
			require.NoError(t, err)
		}
	})
}

// More users than that take RIDs up to those of machines, and there is an end to it.
func TestUserSIDsRunOut(t *testing.T) {
	t.Parallel()
	domain := GenerateDomainIdentity(1, "contoso.com", fixedNow)
	users, err := GenerateUsers(1, 98_990, domain)
	require.NoError(t, err)
	seen := map[string]bool{}
	for _, u := range users {
		require.False(t, seen[u.SID], u.SID)
		rid, err := strconv.Atoi(strings.TrimPrefix(u.SID, domain.DomainSID+"-"))
		require.NoError(t, err)
		require.Less(t, rid, firstNewRID)
		seen[u.SID] = true
	}
	_, err = GenerateUsers(1, 98_991, domain)
	require.ErrorContains(t, err, "98990 users")
}

// Active Directory has 20 characters for a username, whatever number it ends in.
func TestLongUsernamesAreShortened(t *testing.T) {
	t.Parallel()
	domain := GenerateDomainIdentity(1, "contoso.com", fixedNow)
	generate := func(count int, surnames ...string) []*UserIdentity {
		values := builtInUserValues()
		values[valueFirstName] = &weightedPool{values: []WeightedValue{{"james", 1}, {"john", 1}}, upTo: []int{1, 2}}
		pool := &weightedPool{}
		for i, name := range surnames {
			pool.values, pool.upTo = append(pool.values, WeightedValue{name, 1}), append(pool.upTo, i+1)
		}
		values[valueSurname] = pool
		users, err := generateUsers(1, count, domain, values)
		require.NoError(t, err)
		return users
	}

	t.Run("the end of the name gives way", func(t *testing.T) {
		t.Parallel()
		users := generate(10_001, "featherstonehaug")
		for i, want := range map[int]string{
			0: "jfeatherstonehaug", 1: "jfeatherstonehaug2", 998: "jfeatherstonehaug999",
			999: "jfeatherstonehau1000", 9999: "jfeatherstoneha10000",
		} {
			require.Equal(t, want, users[i].Username)
		}
		u := users[999]
		require.Equal(t, strings.ToLower(u.FirstName)+".featherstonehaug1000@contoso.com", u.UPN, "only the username is short")
		require.Equal(t, u.UPN, u.Email)
		require.Equal(t, titleCase(u.FirstName)+" Featherstonehaug (1000)", u.DisplayName)
	})

	t.Run("names stay unique", func(t *testing.T) {
		t.Parallel()
		// Shortened, the first two are the same, and also the third with a number.
		surnames := []string{"featherstonehaug", "featherstonehaux", "featherstonehau"}
		users := generate(9000, surnames...)
		seen, count, shortened := map[string]bool{}, map[string]int{}, 0
		for _, u := range users {
			require.LessOrEqual(t, len(u.Username), 20, u.Username)
			for _, name := range []string{u.Username, u.UPN, u.DN} {
				require.False(t, seen[name], name)
				seen[name] = true
			}
			digits := strings.TrimLeft(u.Username, "abcdefghijklmnopqrstuvwxyz")
			local, _, _ := strings.Cut(u.UPN, "@")
			require.Equal(t, digits, strings.TrimLeft(local, "abcdefghijklmnopqrstuvwxyz."), "the number is the same everywhere")
			// A name that fits is the one that it always was.
			base := "j" + u.LastName
			count[base]++
			want := base
			if count[base] > 1 {
				want += strconv.Itoa(count[base])
			}
			if len(want) <= 20 {
				require.Equal(t, want, u.Username)
			} else {
				shortened++
			}
		}
		require.Greater(t, shortened, 3000)
	})
}
