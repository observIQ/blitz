package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/dispatch"
	"github.com/stretchr/testify/require"
)

// recordOf tells whose record starts at a line.
var recordOf = map[string]*regexp.Regexp{
	"json":     regexp.MustCompile(`(?m)^\{"component"`),
	"nginx":    regexp.MustCompile(`(?m)^[0-9a-f.:]+ - \S+ \[`),
	"postgres": regexp.MustCompile(`(?m)^\d{4}-\d\d-\d\d \S+ UTC \[`),
	"wel":      regexp.MustCompile(`(?m)^<Event xmlns=`),
}

// addRecords adds the number of records that each type of generator has in data.
func addRecords(records map[string]int, data []byte) {
	for name, start := range recordOf {
		if n := len(start.FindAllIndex(data, -1)); n > 0 {
			records[name] += n
		}
	}
}

func recordsIn(t *testing.T, path string) map[string]int {
	t.Helper()
	records := map[string]int{}
	data, err := os.ReadFile(path) // #nosec G304 -- test temp file
	if !os.IsNotExist(err) {
		require.NoError(t, err)
	}
	addRecords(records, data)
	return records
}

// runEntries runs the CLI with a generators: list. It returns the records of each
// type that reached the output, the log, and the error of the run.
func runEntries(t *testing.T, entries string) (records map[string]int, log string, err error) {
	t.Helper()
	dir := t.TempDir()
	out, logPath := filepath.Join(dir, "out.log"), filepath.Join(dir, "blitz.log")
	origFile := configFile
	t.Cleanup(func() { configFile = origFile })
	configFile = writeConfig(t, fmt.Sprintf(`logging: {type: file, file: {path: '%s'}}
generators:
%s
output: {type: file, file: {path: '%s'}}
metrics: {port: %d}
`, logPath, entries, out, freePort(t)))
	ended := make(chan error, 1)
	go func() { ended <- run(nil, nil) }()
	select {
	case err = <-ended:
	case <-time.After(time.Minute):
		require.Fail(t, "blitz does not end")
	}
	written, readErr := os.ReadFile(logPath) // #nosec G304 -- test temp file
	require.NoError(t, readErr)
	return recordsIn(t, out), string(written), err
}

// The entries finish at different times, and not in the order of the list.
const threeEntries = `  - {type: json, count: 60, json: {workers: 2, rate: 5ms}}
  - {type: nginx, count: 7, nginx: {workers: 1, rate: 1ms}}
  - {type: postgres, count: 150, postgres: {workers: 3, rate: 1ms}}
`

// TestRunGivesEachEntryItsCount pins that every entry of a list stops at its own
// count, and that the run ends once all of them have.
func TestRunGivesEachEntryItsCount(t *testing.T) {
	records, log, err := runEntries(t, threeEntries)
	require.NoError(t, err)
	require.Equal(t, map[string]int{"json": 60, "nginx": 7, "postgres": 150}, records)
	require.Contains(t, log, `"records_delivered":217`)
	require.Contains(t, log, `"entry":"generators[1] (nginx)","count":7`)
}

// TestRunWithEntriesOfOneTypeAndCount pins that equal entries do not share a count.
func TestRunWithEntriesOfOneTypeAndCount(t *testing.T) {
	const one = "  - {type: json, count: 1, json: {rate: 1ms}}\n"
	records, _, err := runEntries(t, one+one+one)
	require.NoError(t, err)
	require.Equal(t, map[string]int{"json": 3}, records)
}

// TestRunWithAnEntryWithoutACount pins that such an entry goes on until the others
// have their counts, and does not keep the run alive.
func TestRunWithAnEntryWithoutACount(t *testing.T) {
	records, _, err := runEntries(t, "  - {type: wel, wel: {workers: 1, rate: 1ms}}\n"+threeEntries)
	require.NoError(t, err)
	require.Greater(t, records["wel"], 7, "it went on after the first count was reached")
	delete(records, "wel")
	require.Equal(t, map[string]int{"json": 60, "nginx": 7, "postgres": 150}, records)
}

// TestRunCountTakesPrecedenceOverEntries pins that --generator-count limits the whole
// list, also when it is higher than the counts of the entries.
func TestRunCountTakesPrecedenceOverEntries(t *testing.T) {
	for _, total := range []int{20, 400} {
		t.Run(fmt.Sprint(total), func(t *testing.T) {
			setFlag(t, "generator-count", fmt.Sprint(total))
			records, _, err := runEntries(t, threeEntries)
			require.NoError(t, err)
			require.Equal(t, total, records["json"]+records["nginx"]+records["postgres"])
		})
	}
}

// TestRunIgnoresTheCountOfANopEntry pins that a generator that makes nothing does not
// keep the others from ending the run.
func TestRunIgnoresTheCountOfANopEntry(t *testing.T) {
	records, log, err := runEntries(t, "  - {type: nop, count: 3}\n"+threeEntries)
	require.NoError(t, err)
	require.Equal(t, map[string]int{"json": 60, "nginx": 7, "postgres": 150}, records)
	require.Contains(t, log, `"entry":"generators[0] (nop)"`)
	require.Contains(t, log, "its count is ignored")
}

// windowsDownForGood takes down the machines with Windows, so that only wel stops.
func windowsDownForGood(t *testing.T) {
	before := dispatch.EffectsOf
	t.Cleanup(func() { dispatch.EffectsOf = before })
	from := time.Now().Add(-time.Hour)
	dispatch.EffectsOf = func(env *datagen.Environment) []condition.Effect {
		var out []condition.Effect
		for _, m := range env.Machines() {
			if s, ok := m.Identity.(*datagen.SystemIdentity); ok && s.OSInfo.Type == "windows" {
				out = append(out, condition.Effect{Target: datagen.Endpoint{MachineID: m.ID}, From: from, Absent: true})
			}
		}
		return out
	}
}

// TestRunWithAnEntryThatIsDownForGood pins that the other entries still deliver their
// counts, whichever is first, and that the error names the one that did not.
func TestRunWithAnEntryThatIsDownForGood(t *testing.T) {
	const down = "  - {type: wel, count: 9, wel: {workers: 1, rate: 1ms}}\n"
	// nginx takes two seconds, so the wait learns in the middle of it that wel is down.
	const others = "  - {type: nginx, count: 40, nginx: {workers: 1, rate: 50ms}}\n" +
		"  - {type: postgres, count: 7, postgres: {workers: 1, rate: 1ms}}\n"
	for name, tc := range map[string]struct {
		entries string
		at      int
	}{"first": {down + others, 0}, "last": {others + down, 2}} {
		t.Run(name, func(t *testing.T) {
			windowsDownForGood(t)
			records, log, err := runEntries(t, tc.entries)
			require.EqualError(t, err, fmt.Sprintf("generators[%d] (wel): 0 of 9 records delivered, every machine is down for good", tc.at))
			require.Equal(t, map[string]int{"nginx": 40, "postgres": 7}, records)
			require.Contains(t, log, "can never be reached, exiting")
		})
	}
}

// flakySplunk refuses every second request, and counts the records of the others.
type flakySplunk struct {
	mu       sync.Mutex
	requests int
	refused  int            // records
	records  map[string]int // of each type that it took
	err      error
}

func (s *flakySplunk) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	got := map[string]int{}
	n := 0
	for dec := json.NewDecoder(r.Body); dec.More(); n++ {
		var e struct{ Event json.RawMessage }
		if err := dec.Decode(&e); err != nil {
			s.err = err
			return
		}
		text := []byte(e.Event)
		var line string
		if json.Unmarshal(e.Event, &line) == nil {
			text = []byte(line)
		}
		addRecords(got, text)
	}
	s.requests++
	if s.requests%2 == 1 {
		s.refused += n
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	for name, taken := range got {
		s.records[name] += taken
	}
	_, _ = w.Write([]byte(`{"text":"Success","code":0}`))
}

// TestRunGivesEachEntryItsCountWhenSendsFail pins the counts with an output that
// sends the records of all entries together, later, and loses half of the batches.
func TestRunGivesEachEntryItsCountWhenSendsFail(t *testing.T) {
	splunk := &flakySplunk{records: map[string]int{}}
	srv := httptest.NewServer(splunk)
	defer srv.Close()
	origFile := configFile
	t.Cleanup(func() { configFile = origFile })
	configFile = writeConfig(t, fmt.Sprintf(`generators:
%s
output: {type: hec, hec: {host: 127.0.0.1, port: %d, token: t, workers: 2, batchSize: 10, batchTimeout: 20ms, enableAck: false, enableTLS: false}}
metrics: {port: %d}
`, threeEntries, srv.Listener.Addr().(*net.TCPAddr).Port, freePort(t)))
	runEnds(t)
	splunk.mu.Lock()
	defer splunk.mu.Unlock()
	require.NoError(t, splunk.err)
	require.Positive(t, splunk.refused)
	require.Equal(t, map[string]int{"json": 60, "nginx": 7, "postgres": 150}, splunk.records)
}
