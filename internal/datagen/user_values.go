package datagen

import (
	"errors"
	"fmt"
	"math"
	"math/rand"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// WeightedValue is a value and its share of the draws, relative to the others.
type WeightedValue struct {
	Value  string
	Weight uint32 // at least 1
}

// The names of the values that users are made of.
const (
	valueFirstName  = "first_name"
	valueSurname    = "surname"
	valueDepartment = "department"
	valueTitle      = "title"
)

// UserValueNames lists the values that users are made of, by the names that
// Contributor.Values takes.
func UserValueNames() []string {
	return []string{valueFirstName, valueSurname, valueDepartment, valueTitle}
}

// userValues is what generateUsers draws from.
type userValues map[string]*weightedPool

func builtInUserValues() userValues {
	return userValues{
		valueFirstName: evenPool(FirstNames), valueSurname: evenPool(Surnames),
		valueDepartment: evenPool(Departments), valueTitle: evenPool(Titles),
	}
}

// weightedPool draws values by weight.
type weightedPool struct {
	values []WeightedValue
	upTo   []int // the sum of the weights up to and including each value
}

func newWeightedPool(values []WeightedValue) (*weightedPool, error) {
	if len(values) == 0 {
		return nil, errors.New("there are no values")
	}
	p := &weightedPool{values: values, upTo: make([]int, len(values))}
	sum := int64(0)
	for i, v := range values {
		sum += int64(v.Weight)
		if sum > math.MaxInt32 {
			return nil, fmt.Errorf("the weights add up to more than %d", math.MaxInt32)
		}
		p.upTo[i] = int(sum)
	}
	return p, nil
}

func evenPool(names *Pool[string]) *weightedPool {
	p := &weightedPool{}
	for i, name := range names.items {
		p.values = append(p.values, WeightedValue{name, 1})
		p.upTo = append(p.upTo, i+1)
	}
	return p
}

// random takes one draw from r. With equal weights of 1 it is the draw of
// Pool.Random.
func (p *weightedPool) random(r *rand.Rand) string {
	n := r.Intn(p.upTo[len(p.upTo)-1]) // #nosec G404
	return p.values[sort.SearchInts(p.upTo, n+1)].Value
}

// namePattern is what a first name or surname looks like. They become part of
// usernames and mail addresses, which take little else.
var namePattern = regexp.MustCompile(`^[A-Za-z]([A-Za-z'-]*[A-Za-z])?$`)

// maxNameLength keeps usernames within maxUsernameLength, with an initial and a number
// below 1000. A higher one shortens the name, see numberedUsername.
const maxNameLength = 16

// contributeUserValues lets c, which may be nil, change what users are made of.
func contributeUserValues(c Contributor) (userValues, error) {
	out := builtInUserValues()
	if c == nil {
		return out, nil
	}
	for _, name := range UserValueNames() {
		err := c.Values(name, out[name].values, func(values []WeightedValue) error {
			for _, v := range values {
				if err := checkUserValue(name, v); err != nil {
					return err
				}
			}
			pool, err := newWeightedPool(values)
			if err != nil {
				return err
			}
			out[name] = pool
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func checkUserValue(name string, v WeightedValue) error {
	switch {
	case v.Value == "" || strings.TrimSpace(v.Value) != v.Value || strings.ContainsFunc(v.Value, func(r rune) bool { return !unicode.IsPrint(r) }):
		return fmt.Errorf("%q is empty, or has a control character or outer spaces", v.Value)
	case name == valueDepartment && strings.ContainsAny(v.Value, `,=+<>#;"\`):
		return fmt.Errorf("%q has a character with a meaning in the names of directory entries", v.Value)
	case (name == valueFirstName || name == valueSurname) && (len(v.Value) > maxNameLength || !namePattern.MatchString(v.Value)):
		return fmt.Errorf("%q cannot become part of a username: it takes up to %d letters, hyphens and apostrophes", v.Value, maxNameLength)
	case name == valueDepartment:
		return checkLength(name, v.Value, maxDepartmentLength)
	}
	return nil
}
