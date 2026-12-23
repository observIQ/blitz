package traffic

import (
	"testing"
	"time"

	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/require"
)

var nginx = datagen.Endpoint{MachineID: "system/a", Software: "nginx"}

func perSecond(n int64) []Rate { return []Rate{{"system/a", "nginx", n}} }

func TestTheRatesOfAllInstancesAddUp(t *testing.T) {
	r := NewRates()
	_, ok := r.at(nginx, 0)
	require.False(t, ok)
	r.Set("a", 5, perSecond(3))
	r.Set("b", 5, append(perSecond(4), Rate{"system/b", "nginx", 1}))
	micros, ok := r.at(nginx, -100)
	require.True(t, ok, "the first rates hold for all time")
	require.EqualValues(t, 7, micros)
	for _, e := range []datagen.Endpoint{{MachineID: "system/a"}, {MachineID: "system/a", Software: "x"}, {MachineID: "system/0", Software: "nginx"}} {
		_, ok = r.at(e, 0)
		require.False(t, ok, "%v", e)
	}
	r.Drop("a")
	micros, _ = r.at(nginx, 0)
	require.EqualValues(t, 4, micros)
}

func TestNewRatesHoldFromAWindowOn(t *testing.T) {
	r := NewRates()
	r.Set("a", 1, perSecond(3))
	r.Set("a", 10, perSecond(3))
	r.Set("a", 20, perSecond(5))
	for window, want := range map[int64]int64{0: 3, 19: 3, 20: 5, 1000: 5} {
		micros, _ := r.at(nginx, window)
		require.Equal(t, want, micros, window)
	}
	// It goes on after another restart.
	r.Set("a", 30, perSecond(5))
	micros, _ := r.at(nginx, 25)
	require.EqualValues(t, 5, micros)
}

// An instance can change its rates more than once in a window. The last ones count.
func TestRatesThatChangeTwiceInAWindow(t *testing.T) {
	r, other := NewRates(), NewRates()
	r.Set("a", 0, perSecond(1))
	for i, n := range []int64{5, 3, 4, 2} {
		r.Set("a", 10, perSecond(n))
		data, err := r.Marshal(Always)
		require.NoError(t, err)
		news, err := other.Merge(data)
		require.NoError(t, err)
		require.True(t, news)
		for _, rates := range []*Rates{r, other} {
			micros, _ := rates.at(nginx, 10+int64(i))
			require.EqualValues(t, n, micros)
			micros, _ = rates.at(nginx, 9)
			require.EqualValues(t, 1, micros)
		}
	}
}

func TestEveryInstanceEndsUpWithTheSameRates(t *testing.T) {
	pass := func(from, to *Rates) bool {
		data, err := from.Marshal(Always)
		require.NoError(t, err)
		news, err := to.Merge(data)
		require.NoError(t, err)
		return news
	}
	a, b, c := NewRates(), NewRates(), NewRates()
	a.Set("a", 0, perSecond(1))
	b.Set("b", 0, perSecond(10))
	require.True(t, pass(a, b))
	require.True(t, pass(b, a))
	require.False(t, pass(a, b), "it ends")
	// a leaves for good. c hears of it from b.
	c.Set("c", 0, perSecond(100))
	require.True(t, pass(b, c))
	micros, _ := c.at(nginx, 0)
	require.EqualValues(t, 111, micros)

	// What comes late is put in its place.
	late := NewRates()
	late.Set("a", 0, perSecond(1))
	late.Set("a", 20, perSecond(3))
	news, err := late.Merge([]byte(`{"a":[{"from":10,"rates":[{"machine_id":"system/a","software":"nginx","micros_per_second":2}]}]}`))
	require.NoError(t, err)
	require.True(t, news)
	for window, want := range map[int64]int64{5: 1, 15: 2, 25: 3} {
		micros, _ := late.at(nginx, window)
		require.Equal(t, want, micros)
	}

	// Two rates of one name for the same window, as after a lost message.
	x, y := NewRates(), NewRates()
	x.Set("a", 0, perSecond(1))
	y.Set("a", 0, perSecond(2))
	pass(x, y)
	pass(y, x)
	for _, r := range []*Rates{x, y} {
		micros, _ = r.at(nginx, 0)
		require.EqualValues(t, 2, micros)
	}
}

func TestMarshalLeavesOutWhatIsOver(t *testing.T) {
	r := NewRates()
	r.Set("a", 0, perSecond(1))
	r.Set("a", 10, perSecond(2))
	r.Set("a", 20, perSecond(3))
	data, err := r.Marshal(15)
	require.NoError(t, err)
	require.JSONEq(t, `{"a":[
		{"from":10,"rates":[{"machine_id":"system/a","software":"nginx","micros_per_second":2}]},
		{"from":20,"rates":[{"machine_id":"system/a","software":"nginx","micros_per_second":3}]}]}`, string(data))
}

func TestMergeRefusesWhatItCannotUse(t *testing.T) {
	for _, data := range []string{
		`{`, `[]`,
		`{"a":[{"from":0,"rates":[{"machine_id":"a","micros_per_second":-1}]}]}`,
		`{"a":[{"from":0,"rates":[{"machine_id":"a","micros_per_second":1000000000001}]}]}`,
		`{"a":[{"from":0,"rates":[{"machine_id":"b"},{"machine_id":"a"}]}]}`,
		`{"a":[{"from":0,"rates":[{"machine_id":"b"},{"machine_id":"b"}]}]}`,
	} {
		_, err := NewRates().Merge([]byte(data))
		require.Error(t, err, data)
	}
}

func TestRatesOfTheGeneratorsInAnEnvironment(t *testing.T) {
	env := environment(t, 0)
	a, b := env.Machines()[0], env.Machines()[1]
	env.Bind(b, datagen.GeneratorBinding{Type: "nginx", Program: "nginx", Workers: 2, Rate: time.Second})
	env.Bind(b, datagen.GeneratorBinding{Type: "nginx", Program: "nginx", Workers: 1, Rate: 100 * time.Millisecond, Share: 0.5})
	env.Bind(a, datagen.GeneratorBinding{Type: "nginx", Program: "nginx", Workers: 1, Rate: time.Minute})
	env.Bind(a, datagen.GeneratorBinding{Type: "hardware", ShowsComponents: true, Workers: 1, Rate: time.Second})
	env.Bind(a, datagen.GeneratorBinding{Type: "hostmetrics", Workers: 1, Rate: time.Second})
	for _, m := range env.Machines() {
		if m.Kind == datagen.KindNetworkSystem {
			env.Bind(m, datagen.GeneratorBinding{Type: "flow", Workers: 1, Rate: time.Second})
		}
	}
	got := RatesOf(env)
	want := []Rate{{a.ID, "nginx", 16667}, {b.ID, "nginx", 7_000_000}}
	if a.ID > b.ID {
		want[0], want[1] = want[1], want[0]
	}
	require.Equal(t, want, got)
}

// Everything that RatesOf gives can be merged by another instance.
func TestRatesHaveALimit(t *testing.T) {
	env := environment(t, 0)
	m := env.Machines()[0]
	for range 3 {
		env.Bind(m, datagen.GeneratorBinding{Type: "nginx", Program: "nginx", Workers: 1000, Rate: time.Microsecond})
	}
	r := NewRates()
	r.Set("a", 0, RatesOf(env))
	data, err := r.Marshal(0)
	require.NoError(t, err)
	other := NewRates()
	_, err = other.Merge(data)
	require.NoError(t, err)
	rate, ok := other.at(datagen.Endpoint{MachineID: m.ID, Software: "nginx"}, 0)
	require.True(t, ok)
	require.Equal(t, int64(1_000_000_000_000), rate)
}
