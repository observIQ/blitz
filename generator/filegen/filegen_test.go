package filegen

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
	"go.uber.org/zap/zaptest/observer"
)

// mockConsumer implements embed.LogConsumer for testing.
type mockConsumer struct {
	mu         sync.Mutex
	records    []embed.LogRecord
	errors     []error
	consumeErr error
	delay      time.Duration
}

func newMockConsumer() *mockConsumer {
	return &mockConsumer{
		records: make([]embed.LogRecord, 0),
	}
}

func (m *mockConsumer) ConsumeLogs(ctx context.Context, records []embed.LogRecord) error {
	if m.delay > 0 {
		select {
		case <-time.After(m.delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.consumeErr != nil {
		m.errors = append(m.errors, m.consumeErr)
		return m.consumeErr
	}

	for i := range records {
		m.records = append(m.records, records[i])
	}
	return nil
}

func (m *mockConsumer) getWrites() []embed.LogRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]embed.LogRecord, len(m.records))
	copy(out, m.records)
	return out
}

func (m *mockConsumer) getErrors() []error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]error(nil), m.errors...)
}

func (m *mockConsumer) setConsumeError(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.consumeErr = err
}

// Compile-time assertion: the migrated generator satisfies embed.ProducerModule.
var _ embed.ProducerModule = (*FileLogGenerator)(nil)

func TestFileLogGenerator_Name(t *testing.T) {
	logger := zaptest.NewLogger(t)

	tmpfile, err := os.CreateTemp("", "test*.log")
	require.NoError(t, err)
	defer os.Remove(tmpfile.Name())
	tmpfile.Close()

	gen, err := New(logger, 1, 100*time.Millisecond, tmpfile.Name(), true, 0, newMockConsumer(), nil, embed.NopTelemetry())
	require.NoError(t, err)
	assert.Equal(t, componentName, gen.Name())
}

func TestFileLogGenerator_NilConsumer(t *testing.T) {
	logger := zaptest.NewLogger(t)
	gen, err := New(logger, 1, 100*time.Millisecond, "/tmp/test.log", true, 0, nil, nil, embed.NopTelemetry())
	assert.Error(t, err)
	assert.Nil(t, gen)
	assert.Contains(t, err.Error(), "consumer cannot be nil")
}

func TestNewFileLogGenerator(t *testing.T) {
	logger := zaptest.NewLogger(t)

	tests := []struct {
		name    string
		workers int
		rate    time.Duration
		source  string
		wantErr bool
	}{
		{
			name:    "valid config with file",
			workers: 2,
			rate:    100 * time.Millisecond,
			source:  "/tmp/test.log",
			wantErr: false,
		},
		{
			name:    "invalid workers",
			workers: 0,
			rate:    100 * time.Millisecond,
			source:  "/tmp/test.log",
			wantErr: true,
		},
		{
			name:    "invalid rate",
			workers: 1,
			rate:    0,
			source:  "/tmp/test.log",
			wantErr: true,
		},
		{
			name:    "empty source",
			workers: 1,
			rate:    100 * time.Millisecond,
			source:  "",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gen, err := New(logger, tt.workers, tt.rate, tt.source, true, 0, newMockConsumer(), nil, embed.NopTelemetry())
			if tt.wantErr {
				assert.Error(t, err)
				assert.Nil(t, gen)
			} else {
				assert.NoError(t, err)
				assert.NotNil(t, gen)
			}
		})
	}
}

func TestFileLogGeneratorFileMode(t *testing.T) {
	logger := zaptest.NewLogger(t)

	// Create a temporary file with test data
	tmpfile, err := os.CreateTemp("", "test*.log")
	require.NoError(t, err)
	defer os.Remove(tmpfile.Name())

	testData := []string{
		"Thu Jan 13 15:30:45 2026 test line 1\n",
		"Fri Jan 14 10:20:30 2026 test line 2\n",
		"Mon Jan 17 12:45:00 2026 test line 3\n",
	}

	for _, line := range testData {
		_, err := tmpfile.WriteString(line)
		require.NoError(t, err)
	}
	tmpfile.Close()

	consumer := newMockConsumer()
	gen, err := New(logger, 1, 10*time.Millisecond, tmpfile.Name(), true, 0, consumer, nil, embed.NopTelemetry())
	require.NoError(t, err)

	err = gen.Start(context.Background())
	require.NoError(t, err)

	// Poll until at least one record has been consumed, then stop.
	require.Eventually(t, func() bool {
		return len(consumer.getWrites()) > 0
	}, 5*time.Second, 10*time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err = gen.Stop(ctx)
	cancel()
	require.NoError(t, err)

	writes := consumer.getWrites()
	assert.Greater(t, len(writes), 0)
}

func TestFileLogGeneratorDirectoryMode(t *testing.T) {
	logger := zaptest.NewLogger(t)

	// Create a temporary directory with test files
	tmpdir, err := os.MkdirTemp("", "testdir")
	require.NoError(t, err)
	defer os.RemoveAll(tmpdir)

	// Create test files
	files := []struct {
		name string
		data string
	}{
		{"file1.log", "Thu Jan 13 15:30:45 2026 line from file1\n"},
		{"file2.log", "Fri Jan 14 10:20:30 2026 line from file2\n"},
		{"other.txt", "Mon Jan 17 12:45:00 2026 line from other\n"},
	}

	for _, f := range files {
		path := filepath.Join(tmpdir, f.name)
		err := os.WriteFile(path, []byte(f.data), 0644)
		require.NoError(t, err)
	}

	// Test with directory mode (auto-detected)
	consumer := newMockConsumer()
	gen, err := New(logger, 1, 10*time.Millisecond, tmpdir, true, 0, consumer, nil, embed.NopTelemetry())
	require.NoError(t, err)

	err = gen.Start(context.Background())
	require.NoError(t, err)

	// Poll until at least one record has been consumed, then stop.
	require.Eventually(t, func() bool {
		return len(consumer.getWrites()) > 0
	}, 5*time.Second, 10*time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err = gen.Stop(ctx)
	cancel()
	require.NoError(t, err)

	writes := consumer.getWrites()
	assert.Greater(t, len(writes), 0)
}

func TestFileLogGeneratorNonexistentFile(t *testing.T) {
	logger := zaptest.NewLogger(t)

	gen, err := New(logger, 1, 100*time.Millisecond, "/nonexistent/path/file.log", true, 0, newMockConsumer(), nil, embed.NopTelemetry())
	require.NoError(t, err)

	err = gen.Start(context.Background())
	assert.Error(t, err)
}

func TestFileLogGeneratorStop(t *testing.T) {
	logger := zaptest.NewLogger(t)

	tmpfile, err := os.CreateTemp("", "test*.log")
	require.NoError(t, err)
	defer os.Remove(tmpfile.Name())

	// Write test data
	_, err = tmpfile.WriteString("Thu Jan 13 15:30:45 2026 test line\n")
	require.NoError(t, err)
	tmpfile.Close()

	gen, err := New(logger, 1, 100*time.Millisecond, tmpfile.Name(), true, 0, newMockConsumer(), nil, embed.NopTelemetry())
	require.NoError(t, err)

	err = gen.Start(context.Background())
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err = gen.Stop(ctx)
	require.NoError(t, err)
}

func TestFileLogGeneratorWriteError(t *testing.T) {
	logger := zaptest.NewLogger(t)

	tmpfile, err := os.CreateTemp("", "test*.log")
	require.NoError(t, err)
	defer os.Remove(tmpfile.Name())

	_, err = tmpfile.WriteString("Thu Jan 13 15:30:45 2026 test line\n")
	require.NoError(t, err)
	tmpfile.Close()

	consumer := newMockConsumer()
	consumer.setConsumeError(errors.New("write failed"))
	gen, err := New(logger, 1, 10*time.Millisecond, tmpfile.Name(), true, 0, consumer, nil, embed.NopTelemetry())
	require.NoError(t, err)

	err = gen.Start(context.Background())
	require.NoError(t, err)

	// Poll until the consume error has been recorded, then stop.
	require.Eventually(t, func() bool {
		return len(consumer.getErrors()) > 0
	}, 5*time.Second, 10*time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err = gen.Stop(ctx)
	cancel()
	require.NoError(t, err)
}

func TestFileLogGeneratorMultipleWorkers(t *testing.T) {
	logger := zaptest.NewLogger(t)

	tmpfile, err := os.CreateTemp("", "test*.log")
	require.NoError(t, err)
	defer os.Remove(tmpfile.Name())

	for i := range 10 {
		_, err := tmpfile.WriteString("Thu Jan 13 15:30:45 2026 test line " + string(rune(i)) + "\n")
		require.NoError(t, err)
	}
	tmpfile.Close()

	consumer := newMockConsumer()
	gen, err := New(logger, 3, 10*time.Millisecond, tmpfile.Name(), true, 0, consumer, nil, embed.NopTelemetry())
	require.NoError(t, err)

	err = gen.Start(context.Background())
	require.NoError(t, err)

	// Poll until at least one record has been consumed, then stop.
	require.Eventually(t, func() bool {
		return len(consumer.getWrites()) > 0
	}, 5*time.Second, 10*time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err = gen.Stop(ctx)
	cancel()
	require.NoError(t, err)

	writes := consumer.getWrites()
	assert.Greater(t, len(writes), 0)
}

// TestTimestampProcessing tests that timestamp directives are properly replaced
func TestTimestampProcessing(t *testing.T) {
	logger := zaptest.NewLogger(t)
	// Create a temporary file for the generator to use
	tmpFile, err := os.CreateTemp(t.TempDir(), "test*.log")
	require.NoError(t, err)
	tmpFile.Close()

	gen, err := New(logger, 1, 100*time.Millisecond, tmpFile.Name(), true, 0, newMockConsumer(), nil, embed.NopTelemetry())
	require.NoError(t, err)

	testCases := []struct {
		name        string
		input       string
		contains    []string // substrings that should appear in output
		notContains []string // substrings that should NOT appear
	}{
		{
			name:        "ISO 8601 UTC directive",
			input:       `<85>1 %Y-%m-%dT%H:%M:%SZ loki.example.com su - ID47 - test`,
			contains:    []string{"<85>1", "loki.example.com", "Z", "20"},
			notContains: []string{"%Y-%m-%dT%H:%M:%SZ"},
		},
		{
			name:        "ctime directive",
			input:       `<134>%c hostname service: alert event`,
			contains:    []string{"<134>", "hostname", "service"},
			notContains: []string{"%c"},
		},
		{
			name:        "BSD format directive",
			input:       `<180>%b %d %H:%M:%S paloalto.firewall threat`,
			contains:    []string{"<180>", "paloalto.firewall", "threat"},
			notContains: []string{"%b", "%d", "%H:%M:%S"},
		},
		{
			name:        "ISO date directive",
			input:       `timestamp=%Y-%m-%d event=test`,
			contains:    []string{"timestamp=", "20", "event=test"},
			notContains: []string{"%Y-%m-%d"},
		},
		{
			name:        "Multiple directives in one line",
			input:       `<134>%c hostname: %Y-%m-%d %H:%M:%S event`,
			contains:    []string{"<134>", "hostname", "20", "event"},
			notContains: []string{"%c", "%Y-%m-%d", "%H:%M:%S"},
		},
		{
			name:        "epoch directives",
			input:       `s=%EPOCH_S ms=%EPOCH_MS us=%EPOCH_US ns=%EPOCH_NS`,
			contains:    []string{"s=", "ms=", "us=", "ns="},
			notContains: []string{"%EPOCH_S", "%EPOCH_MS", "%EPOCH_US", "%EPOCH_NS"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			output := gen.processTimestamps(tc.input)

			// Check that directives are replaced
			for _, shouldContain := range tc.contains {
				assert.Contains(t, output, shouldContain, "output should contain %q", shouldContain)
			}

			// Check that directives themselves are not present
			for _, shouldNotContain := range tc.notContains {
				assert.NotContains(t, output, shouldNotContain, "output should not contain %q", shouldNotContain)
			}
		})
	}
}

func TestReplaceEpochDirectives(t *testing.T) {
	ts := time.Unix(1723556400, 123456789)
	cases := []struct {
		name      string
		directive string
		want      string
	}{
		{"epoch seconds", "%EPOCH_S", "1723556400"},
		{"epoch milliseconds", "%EPOCH_MS", "1723556400123"},
		{"epoch microseconds", "%EPOCH_US", "1723556400123456"},
		{"epoch nanoseconds", "%EPOCH_NS", "1723556400123456789"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := replaceEpochDirectives(tc.directive, ts)
			require.Equal(t, tc.want, got)
			require.Regexp(t, `^\d+$`, got, "integer form: digits only, no fractional part or separators")
		})
	}
}

// TestReplaceEpochDirectives_LeavesSubSecondUntouched guards that the epoch
// short-circuit does not touch %s (or %S), which are rendered later.
func TestReplaceEpochDirectives_LeavesSubSecondUntouched(t *testing.T) {
	ts := time.Unix(1723556400, 123456789)
	require.Equal(t, "%H:%M:%S.%s", replaceEpochDirectives("%H:%M:%S.%s", ts))
}

// TestReplaceEpochDirectives_NegativeCases asserts the epoch pass leaves
// everything that is not an exact %EPOCH_<unit> token untouched: near-miss
// spellings, unknown units, the other directives for parts of a second, and a valid unit
// followed by more letters (which is not a token boundary).
func TestReplaceEpochDirectives_NegativeCases(t *testing.T) {
	ts := time.Unix(1723556400, 123456789)
	cases := []struct {
		name string
		in   string
	}{
		{"no unit", "%EPOCH"},
		{"trailing underscore only", "%EPOCH_"},
		{"unknown unit", "%EPOCH_X"},
		{"lowercase is not our token", "%epoch_s"},
		{"seconds %s", "%s"},
		{"seconds-of-minute %S", "%S"},
		{"millis-of-second %L", "%L"},
		{"micros-of-second %f", "%f"},
		{"percent literal", "100%% done"},
		{"unit followed by letters is not a token", "%EPOCH_SOMETHING"},
		{"ms unit followed by a letter", "%EPOCH_MSX"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.in, replaceEpochDirectives(tc.in, ts),
				"epoch pass must leave non-token input untouched")
		})
	}
}

// TestFileLogGeneratorGlobPatterns tests glob pattern support in source paths
func TestFileLogGeneratorGlobPatterns(t *testing.T) {
	logger := zaptest.NewLogger(t)

	// Create temp directory with multiple test files
	tmpdir := t.TempDir()

	// Create test files matching different patterns
	testFiles := []string{
		"test_rfc5424_1.log",
		"test_rfc5424_2.log",
		"test_rfc3164.log",
		"other_file.log",
	}

	for _, fname := range testFiles {
		f, err := os.Create(filepath.Join(tmpdir, fname))
		require.NoError(t, err)
		_, err = f.WriteString("test log line\n")
		require.NoError(t, err)
		f.Close()
	}

	testCases := []struct {
		name        string
		pattern     string
		expectedMin int
	}{
		{
			name:        "single_glob_wildcard",
			pattern:     filepath.Join(tmpdir, "test_*.log"),
			expectedMin: 3, // Should match test_rfc5424_1.log, test_rfc5424_2.log, test_rfc3164.log
		},
		{
			name:        "specific_glob_pattern",
			pattern:     filepath.Join(tmpdir, "*rfc5424*.log"),
			expectedMin: 2, // Should match test_rfc5424_1.log, test_rfc5424_2.log
		},
		{
			name:        "all_files_wildcard",
			pattern:     filepath.Join(tmpdir, "*.log"),
			expectedMin: 4, // Should match all files
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			consumer := newMockConsumer()
			gen, err := New(logger, 1, 10*time.Millisecond, tc.pattern, true, 0, consumer, nil, embed.NopTelemetry())
			require.NoError(t, err)

			err = gen.Start(context.Background())
			require.NoError(t, err)

			// Poll until at least one line has been written, then stop.
			require.Eventually(t, func() bool {
				return len(consumer.getWrites()) > 0
			}, 5*time.Second, 10*time.Millisecond)

			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			err = gen.Stop(ctx)
			require.NoError(t, err)

			// Should have written at least one line
			writes := consumer.getWrites()
			require.Greater(t, len(writes), 0, "should have written at least one line")
		})
	}
}

// TestFileLogGeneratorGlobDirectories tests glob patterns with directory wildcards
func TestFileLogGeneratorGlobDirectories(t *testing.T) {
	logger := zaptest.NewLogger(t)

	// Create temp directory with subdirectories
	tmpdir := t.TempDir()

	// Create subdirectories matching pattern
	dirs := []string{
		filepath.Join(tmpdir, "syslog_generic"),
		filepath.Join(tmpdir, "syslog_custom"),
		filepath.Join(tmpdir, "other_dir"),
	}

	for _, dir := range dirs {
		err := os.MkdirAll(dir, 0755)
		require.NoError(t, err)

		// Create files in each directory
		for i := 1; i <= 2; i++ {
			fname := filepath.Join(dir, fmt.Sprintf("test_%d.log", i))
			f, err := os.Create(fname)
			require.NoError(t, err)
			_, err = f.WriteString("test log line\n")
			require.NoError(t, err)
			f.Close()
		}
	}

	testCases := []struct {
		name        string
		pattern     string
		expectedMin int
	}{
		{
			name:        "syslog_directory_glob",
			pattern:     filepath.Join(tmpdir, "syslog_*/*.log"),
			expectedMin: 4, // Should match 2 files each from syslog_generic and syslog_custom
		},
		{
			name:        "all_directories_glob",
			pattern:     filepath.Join(tmpdir, "*_*/*.log"),
			expectedMin: 6, // Should match all 2 files from each of the 3 directories
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			consumer := newMockConsumer()
			gen, err := New(logger, 1, 10*time.Millisecond, tc.pattern, true, 0, consumer, nil, embed.NopTelemetry())
			require.NoError(t, err)

			err = gen.Start(context.Background())
			require.NoError(t, err)

			// Poll until at least one line has been written, then stop.
			require.Eventually(t, func() bool {
				return len(consumer.getWrites()) > 0
			}, 5*time.Second, 10*time.Millisecond)

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err = gen.Stop(ctx)
			require.NoError(t, err)

			// Should have written at least one line
			writes := consumer.getWrites()
			require.Greater(t, len(writes), 0, "should have written at least one line")
		})
	}
}

// TestCacheGetSet tests the Cache Get/Set methods
func TestCacheGetSet(t *testing.T) {
	// Test with cache enabled and no TTL
	cache, err := NewCache(true, 0, 10)
	require.NoError(t, err)

	lines := []string{"line1", "line2", "line3"}

	// Test Set
	cache.Set("key1", lines)

	// Test Get - should find the entry
	retrievedLines, found := cache.Get("key1")
	require.True(t, found, "entry should be found in cache")
	require.Equal(t, lines, retrievedLines)

	// Test Get - non-existent key
	_, found = cache.Get("nonexistent")
	require.False(t, found, "non-existent key should not be found")
}

// TestCacheDisabled tests that cache operations are no-ops when disabled
func TestCacheDisabled(t *testing.T) {
	cache, err := NewCache(false, 0, 10)
	require.NoError(t, err)

	lines := []string{"line1", "line2"}

	// Set should be a no-op
	cache.Set("key1", lines)

	// Get should always return false
	_, found := cache.Get("key1")
	require.False(t, found, "Get should return false when cache is disabled")
}

// TestCacheTTLExpiration tests that entries expire after the TTL
func TestCacheTTLExpiration(t *testing.T) {
	// Create cache with 10ms TTL
	cache, err := NewCache(true, 10*time.Millisecond, 10)
	require.NoError(t, err)

	lines := []string{"line1", "line2"}

	cache.Set("key1", lines)

	// Should be found immediately
	_, found := cache.Get("key1")
	require.True(t, found, "entry should be found before TTL expires")

	// Poll until the entry expires (real 10ms TTL). Polling avoids a fixed sleep
	// racing the TTL on a slow CI runner. Making it instant would require injecting
	// a fake clock into the cache (a production change), tracked separately.
	require.Eventually(t, func() bool {
		_, found := cache.Get("key1")
		return !found
	}, 5*time.Second, time.Millisecond)
}

// TestCacheLRUEviction tests that cache respects max size limit
func TestCacheLRUEviction(t *testing.T) {
	// Create cache with max size of 2
	cache, err := NewCache(true, 0, 2)
	require.NoError(t, err)

	lines1 := []string{"1"}
	lines2 := []string{"2"}
	lines3 := []string{"3"}

	cache.Set("key1", lines1)
	cache.Set("key2", lines2)
	cache.Set("key3", lines3) // This should evict key1 (LRU)

	// key1 should be evicted
	_, found := cache.Get("key1")
	require.False(t, found, "key1 should be evicted due to LRU")

	// key2 and key3 should still be present
	_, found = cache.Get("key2")
	require.True(t, found, "key2 should still be in cache")

	_, found = cache.Get("key3")
	require.True(t, found, "key3 should still be in cache")
}

func TestFileLogGenerator_SetCountTracker(t *testing.T) {
	logger := zaptest.NewLogger(t)

	tmpfile, err := os.CreateTemp("", "filegen-tracker-test-*.log")
	require.NoError(t, err)
	defer os.Remove(tmpfile.Name())

	for i := 0; i < 10; i++ {
		_, err := fmt.Fprintf(tmpfile, "test log line %d\n", i)
		require.NoError(t, err)
	}
	tmpfile.Close()

	gen, err := New(logger, 1, 50*time.Millisecond, tmpfile.Name(), true, 0, newMockConsumer(), nil, embed.NopTelemetry())
	require.NoError(t, err)

	assert.Nil(t, gen.tracker, "tracker should be nil initially")

	tracker := count.NewTracker(10)
	gen.SetCountTracker(tracker)
	assert.Equal(t, tracker, gen.tracker)
}

func TestFileLogGenerator_CountLimited(t *testing.T) {
	logger := zaptest.NewLogger(t)

	tmpfile, err := os.CreateTemp("", "filegen-count-test-*.log")
	require.NoError(t, err)
	defer os.Remove(tmpfile.Name())

	for i := 0; i < 10; i++ {
		_, err := fmt.Fprintf(tmpfile, "test log line %d\n", i)
		require.NoError(t, err)
	}
	tmpfile.Close()

	consumer := newMockConsumer()

	gen, err := New(logger, 2, 10*time.Millisecond, tmpfile.Name(), true, 0, consumer, nil, embed.NopTelemetry())
	require.NoError(t, err)

	tracker := count.NewTracker(5)
	gen.SetCountTracker(tracker)

	err = gen.Start(context.Background())
	require.NoError(t, err)

	select {
	case <-tracker.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("tracker should have been exhausted")
	}

	// After tracker exhaustion, no additional records should be produced.
	// Assert the bound holds across a short window instead of sleeping.
	require.Never(t, func() bool {
		return len(consumer.getWrites()) > 5
	}, 100*time.Millisecond, 10*time.Millisecond, "tracker should have halted further writes")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = gen.Stop(ctx)
	require.NoError(t, err)

	writes := consumer.getWrites()
	assert.Equal(t, 5, len(writes), "Expected exactly 5 logs with count tracker")
}

// TestFileLogGenerator_EmptyFileIsNotCounted pins that a file with no
// non-empty lines never takes a permit: nothing is sent, so it is not a
// delivered record.
func TestFileLogGenerator_EmptyFileIsNotCounted(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a-empty.log"), []byte("\n\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "b-full.log"), []byte("line\n"), 0o600))

	consumer := newMockConsumer()
	gen, err := New(zaptest.NewLogger(t), 1, time.Millisecond, dir, true, 0, consumer, nil, embed.NopTelemetry())
	require.NoError(t, err)
	tracker := count.NewTracker(3)
	gen.SetCountTracker(tracker)
	require.NoError(t, gen.Start(context.Background()))
	t.Cleanup(func() { _ = gen.Stop(context.Background()) })

	select {
	case <-tracker.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("count never completed")
	}
	assert.Len(t, consumer.getWrites(), 3, "every counted record was sent")
}

// TestFileLogGenerator_BlankSourceFails pins that random mode, like replay,
// fails at Start when no file has a line to send, instead of looping on
// empty files with nothing logged.
func TestFileLogGenerator_BlankSourceFails(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.log"), []byte("\n\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "b.log"), []byte(""), 0o600))

	gen, err := New(zaptest.NewLogger(t), 1, time.Millisecond, dir, true, 0, newMockConsumer(), nil, embed.NopTelemetry())
	require.NoError(t, err)
	assert.ErrorContains(t, gen.Start(context.Background()), "no non-empty lines")
}

// TestFileLogGenerator_FailedStartRecordsNoWorkers pins that a Start that
// fails before launching workers does not report them as active.
func TestFileLogGenerator_FailedStartRecordsNoWorkers(t *testing.T) {
	for name, replay := range map[string]bool{"replay": true, "random": false} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "a.log"), []byte("\n"), 0o600))
			reader := sdkmetric.NewManualReader()
			tel := embed.TelemetrySettings{MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))}

			gen, err := New(zaptest.NewLogger(t), 1, time.Millisecond, dir, true, 0, newMockConsumer(), nil, tel)
			require.NoError(t, err)
			if replay {
				require.NoError(t, gen.SetReplay())
			}
			require.Error(t, gen.Start(context.Background()))

			var rm metricdata.ResourceMetrics
			require.NoError(t, reader.Collect(context.Background(), &rm))
			for _, sm := range rm.ScopeMetrics {
				for _, m := range sm.Metrics {
					assert.NotEqual(t, "blitz.generator.active_workers", m.Name)
				}
			}
		})
	}
}

// TestFileLogGenerator_WriteErrorCountedOnce pins that a rejected write adds
// one to blitz.generator.write_errors, not one per layer that saw it.
func TestFileLogGenerator_WriteErrorCountedOnce(t *testing.T) {
	for name, replay := range map[string]bool{"replay": true, "random": false} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "in.log")
			require.NoError(t, os.WriteFile(path, []byte("line\n"), 0o600))
			reader := sdkmetric.NewManualReader()
			tel := embed.TelemetrySettings{MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))}

			consumer := newMockConsumer()
			consumer.setConsumeError(errors.New("destination unavailable"))
			gen, err := New(zaptest.NewLogger(t), 1, time.Millisecond, path, true, 0, consumer, nil, tel)
			require.NoError(t, err)
			if replay {
				require.NoError(t, gen.SetReplay())
			}
			require.NoError(t, gen.Start(context.Background()))
			require.Eventually(t, func() bool { return len(consumer.getErrors()) >= 2 }, 5*time.Second, time.Millisecond)
			require.NoError(t, gen.Stop(context.Background()))

			var rm metricdata.ResourceMetrics
			require.NoError(t, reader.Collect(context.Background(), &rm))
			var got int64
			for _, sm := range rm.ScopeMetrics {
				for _, m := range sm.Metrics {
					if m.Name == "blitz.generator.write_errors" {
						for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
							got += dp.Value
						}
					}
				}
			}
			assert.Equal(t, int64(len(consumer.getErrors())), got)
		})
	}
}

// TestFileLogGenerator_WorkersKeepCoveringEveryFile pins that with several
// workers every file keeps being read after the first pass, not only the
// ones at multiples of the worker count.
func TestFileLogGenerator_WorkersKeepCoveringEveryFile(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a", "b", "c"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name+".log"), []byte(name+"\n"), 0o600))
	}
	consumer := newMockConsumer()
	gen, err := New(zaptest.NewLogger(t), 2, time.Millisecond, dir, true, 0, consumer, nil, embed.NopTelemetry())
	require.NoError(t, err)
	require.NoError(t, gen.Start(context.Background()))
	require.Eventually(t, func() bool { return len(consumer.getWrites()) >= 60 }, 5*time.Second, time.Millisecond)
	require.NoError(t, gen.Stop(context.Background()))

	seen := map[string]int{}
	for _, r := range consumer.getWrites() {
		seen[r.Message]++
	}
	for _, name := range []string{"a", "b", "c"} {
		assert.GreaterOrEqual(t, seen[name], 10, "file %s read %d times of %d: %v", name, seen[name], len(consumer.getWrites()), seen)
	}
}

// TestFileLogGenerator_UnreadableFileDoesNotStallWorker pins that a file
// that cannot be read is skipped for the next one, so one bad file cannot
// stop a worker from sending.
func TestFileLogGenerator_UnreadableFileDoesNotStallWorker(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads files regardless of permissions")
	}
	dir := t.TempDir()
	locked := filepath.Join(dir, "a.log")
	require.NoError(t, os.WriteFile(locked, []byte("locked\n"), 0o600))
	require.NoError(t, os.Chmod(locked, 0o000))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "b.log"), []byte("open\n"), 0o600))

	consumer := newMockConsumer()
	gen, err := New(zaptest.NewLogger(t), 1, time.Millisecond, dir, false, 0, consumer, nil, embed.NopTelemetry())
	require.NoError(t, err)
	tracker := count.NewTracker(3)
	gen.SetCountTracker(tracker)
	require.NoError(t, gen.Start(context.Background()))
	t.Cleanup(func() { _ = gen.Stop(context.Background()) })

	select {
	case <-tracker.Done():
	case <-time.After(5 * time.Second):
		t.Fatalf("count never completed: %d writes", len(consumer.getWrites()))
	}
}

// blockingConsumer holds every write until release closes, counting the
// writes in flight.
type blockingConsumer struct {
	inFlight atomic.Int32
	release  chan struct{}
}

func (c *blockingConsumer) ConsumeLogs(ctx context.Context, _ []embed.LogRecord) error {
	c.inFlight.Add(1)
	select {
	case <-c.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// TestFileLogGenerator_EmptyShareDoesNotStallWorker pins that a worker
// whose share of the files has no lines moves on to files outside it. With
// 2 workers and 2 files, worker 0's share is only the empty file.
func TestFileLogGenerator_EmptyShareDoesNotStallWorker(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.log"), []byte("\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "b.log"), []byte("b\n"), 0o600))

	consumer := &blockingConsumer{release: make(chan struct{})}
	gen, err := New(zaptest.NewLogger(t), 2, time.Millisecond, dir, false, 0, consumer, nil, embed.NopTelemetry())
	require.NoError(t, err)
	require.NoError(t, gen.Start(context.Background()))
	t.Cleanup(func() {
		close(consumer.release)
		_ = gen.Stop(context.Background())
	})

	require.Eventually(t, func() bool { return consumer.inFlight.Load() == 2 }, 3*time.Second, time.Millisecond,
		"both workers send from b.log")
}

// TestFileLogGenerator_ReplayEndRecordsNoWorkers pins that a replay without
// a count records no active workers once its one pass ends.
func TestFileLogGenerator_ReplayEndRecordsNoWorkers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "in.log")
	require.NoError(t, os.WriteFile(path, []byte("line\n"), 0o600))
	reader := sdkmetric.NewManualReader()
	tel := embed.TelemetrySettings{MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))}

	consumer := newMockConsumer()
	gen, err := New(zaptest.NewLogger(t), 1, time.Millisecond, path, true, 0, consumer, nil, tel)
	require.NoError(t, err)
	require.NoError(t, gen.SetReplay())
	require.NoError(t, gen.Start(context.Background()))
	t.Cleanup(func() { _ = gen.Stop(context.Background()) })

	activeWorkers := func() int64 {
		var rm metricdata.ResourceMetrics
		require.NoError(t, reader.Collect(context.Background(), &rm))
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				if m.Name == "blitz.generator.active_workers" {
					return m.Data.(metricdata.Gauge[int64]).DataPoints[0].Value
				}
			}
		}
		return -1
	}
	require.Eventually(t, func() bool { return len(consumer.getWrites()) == 1 && activeWorkers() == 0 },
		5*time.Second, time.Millisecond)
}

// TestCommonTimestampPatterns pins the most frequent times to their output, on a day that
// shows the padding.
func TestCommonTimestampPatterns(t *testing.T) {
	at := time.Date(2026, time.January, 5, 3, 4, 5, 6_000_000, time.UTC)
	g := &FileLogGenerator{logger: zaptest.NewLogger(t)}
	for in, want := range map[string]string{
		"%Y-%m-%dT%H:%M:%S":    "2026-01-05T03:04:05",
		"%Y/%m/%d %H:%M:%S":    "2026/01/05 03:04:05",
		"%b %d %H:%M:%S":       "Jan 05 03:04:05",
		"%b %e %T":             "Jan  5 03:04:05",
		"%Y-%m-%dT%H:%M:%S.%s": "2026-01-05T03:04:05.006000000",
		"%b %e %T.%s":          "Jan  5 03:04:05.006000000",
	} {
		assert.Equal(t, want, g.processTimestampsAt(in, at), in)
	}
}

// TestDirectivePatternStartsWithPercent guards the speed for lines with few directives or
// none: with one fixed first character, regexp skips the text in between.
func TestDirectivePatternStartsWithPercent(t *testing.T) {
	prefix, _ := directivePattern.LiteralPrefix()
	assert.Equal(t, "%", prefix)
}

func BenchmarkProcessTimestamps(b *testing.B) {
	g := &FileLogGenerator{logger: zap.NewNop()}
	for name, line := range map[string]string{
		"utc":   `10.1.2.3 - - [%d/%b/%Y:%H:%M:%S +0000] "GET / HTTP/1.1" 200 12`,
		"iso":   `{"time":"%Y-%m-%dT%H:%M:%SZ","message":"started"}`,
		"local": "<165>%b %e %T host proc[10]: started",
		"none":  strings.Repeat("text without a directive, ", 160),
	} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				g.processTimestamps(line)
			}
		})
	}
}

// TestTimestampsThatSayUTCAreUTC pins that a time with a zone written as text that means UTC
// is in UTC, and that other times stay local.
func TestTimestampsThatSayUTCAreUTC(t *testing.T) {
	at := time.Date(2026, time.January, 5, 2, 30, 5, 6_000_000, time.FixedZone("", 5*3600+1800))
	g := &FileLogGenerator{logger: zaptest.NewLogger(t)}
	for in, want := range map[string]string{
		"a=%Y-%m-%dT%H:%M:%SZ b":        "a=2026-01-04T21:00:05Z b",
		"a=%Y-%m-%dT%H:%M:%S.%3NZ b":    "a=2026-01-04T21:00:05.006Z b",
		"a=%Y-%m-%dT%H:%M:%S.000Z b":    "a=2026-01-04T21:00:05.000Z b",
		"a=%Y-%m-%dT%H:%M:%S.000000Z b": "a=2026-01-04T21:00:05.000000Z b",
		"a=%Y-%m-%dT%H:%M:%S.000 b":     "a=2026-01-05T02:30:05.000 b",
		"%Y-%m-%dT%H:%M:%S.0Z %H:%M":    "2026-01-04T21:00:05.0Z 02:30",
		"a=%Y-%m-%dT%H:%M:%S.%6NZ b":    "a=2026-01-04T21:00:05.006000Z b",
		"a=%Y-%m-%dT%H:%M:%S.%NZ b":     "a=2026-01-04T21:00:05.006000000Z b",
		"a=%Y-%m-%dT%H:%M:%S.%LZ b":     "a=2026-01-04T21:00:05.006Z b",
		"a=%Y-%m-%dT%H:%M:%S.%sZ b":     "a=2026-01-04T21:00:05.006000000Z b",
		"%FT%TZ":                        "2026-01-04T21:00:05Z",
		"%FT%T,%3NZ":                    "2026-01-04T21:00:05,006Z",
		"%Y-%m-%d %H:%M:%SZ":            "2026-01-04 21:00:05Z",
		"%Y%m%dT%H%M%SZ":                "20260104T210005Z",
		"%Y-%m-%dT%H:%MZ":               "2026-01-04T21:00Z",
		"%y%m%d%H%M%SZ":                 "260104210005Z",
		"at %H:%M:%S UTC":               "at 21:00:05 UTC",
		"[%d/%b/%Y:%H:%M:%S +0000]":     "[04/Jan/2026:21:00:05 +0000]",
		"%Y-%m-%dT%H:%M:%S+00:00":       "2026-01-04T21:00:05+00:00",
		"%b %e %Y %H:%M:%S.%3N UTC":     "Jan  4 2026 21:00:05.006 UTC",
		"%a, %d %b %Y %H:%M:%S GMT":     "Sun, 04 Jan 2026 21:00:05 GMT",
		"%Y %b %e %H:%M:%S GMTuno":      "2026 Jan  4 21:00:05 GMTuno",
		"%m/%d/%Y %I:%M:%S %p UTC":      "01/04/2026 09:00:05 PM UTC",
		"%a %b %e %T UTC %Y":            "Sun Jan  4 21:00:05 UTC 2026",
		"%a %b %d %H:%M:%S %Y UTC":      "Sun Jan 04 21:00:05 2026 UTC",
		"%c UTC":                        "Sun Jan 04 21:00:05 2026 UTC",
		"%Y-%m-%d %H:%M:%S GMT+0000":    "2026-01-04 21:00:05 GMT+0000",
		"%FT%T UTC+00:00":               "2026-01-04T21:00:05 UTC+00:00",
		"%F %T UTC-0000":                "2026-01-04 21:00:05 UTC-0000",
		"%F %T UTC+0":                   "2026-01-04 21:00:05 UTC+0",
		"%F %T Z":                       "2026-01-04 21:00:05 Z",
		"%F %T+00":                      "2026-01-04 21:00:05+00",
		"%F %T (UTC)":                   "2026-01-04 21:00:05 (UTC)",
		"%F %T [UTC]":                   "2026-01-04 21:00:05 [UTC]",
		"%Y%m%dT%H%M%SZ_report":         "20260104T210005Z_report",
		"%FT%TZ1":                       "2026-01-04T21:00:05Z1",
		"%d.%m.%Y %H.%M.%S UTC":         "04.01.2026 21.00.05 UTC",
		"%d-%b-%y %I.%M.%S.%6N %p UTC":  "04-Jan-26 09.00.05.006000 PM UTC",
		"%F,%TZ":                        "2026-01-04,21:00:05Z",
		"%F, %T UTC":                    "2026-01-04, 21:00:05 UTC",
		"%F  %T UTC":                    "2026-01-04  21:00:05 UTC",
		"%a,%d %b %Y %T GMT":            "Sun,04 Jan 2026 21:00:05 GMT",
		"%d%H%MZ":                       "042100Z",
		"%HZ-%d":                        "21Z-04",
		"%T UTC %Y-%m-%d":               "21:00:05 UTC 2026-01-04",
		"%T GMT %Y/%m/%d":               "21:00:05 GMT 2026/01/04",
		"%T.%3N UTC %a %b %d %Y":        "21:00:05.006 UTC Sun Jan 04 2026",
		"%T UTC %d %b %Y up":            "21:00:05 UTC 04 Jan 2026 up",
		"%TZ %FT%TZ":                    "21:00:05Z 2026-01-04T21:00:05Z",
		"%FT%X.%sZ":                     "2026-01-04T21:00:05.006000000Z",
		"%FT%TZ/%FT%TZ":                 "2026-01-04T21:00:05Z/2026-01-04T21:00:05Z",
		"%F %T UTC:10.0.0.1(5432):u@d":  "2026-01-04 21:00:05 UTC:10.0.0.1(5432):u@d",
		"[%F %T UTC]ERROR":              "[2026-01-04 21:00:05 UTC]ERROR",
		"[%F %T UTC]1234":               "[2026-01-04 21:00:05 UTC]1234",
		"%F %T (UTC)INFO":               "2026-01-04 21:00:05 (UTC)INFO",
		"[%F %T +0000]: x":              "[2026-01-04 21:00:05 +0000]: x",
		"%F %T +0000: x":                "2026-01-04 21:00:05 +0000: x",
		"%F %T UTC - x":                 "2026-01-04 21:00:05 UTC - x",
		"%F %T GMT +0000":               "2026-01-04 21:00:05 GMT +0000",
		"%F|%TZ|x":                      "2026-01-04|21:00:05Z|x",
		"%F;%T UTC":                     "2026-01-04;21:00:05 UTC",
		"[%F] [%TZ]":                    "[2026-01-04] [21:00:05Z]",
		`"%F","%TZ"`:                    `"2026-01-04","21:00:05Z"`,
		"%T UTC (%a %b %e %Y)":          "21:00:05 UTC (Sun Jan  4 2026)",
		"%Y%m%dT%H%M%SZ-0-ABC.log":      "20260104T210005Z-0-ABC.log",
		"%Y-%m-%dT%H:%M:%SZ-1-A":        "2026-01-04T21:00:05Z-1-A",
		"%FT%TZ-07:00 x":                "2026-01-04T21:00:05Z-07:00 x",
		"%F %T Z-Wave":                  "2026-01-05 02:30:05 Z-Wave",
		`%F %T Z:\a`:                    `2026-01-05 02:30:05 Z:\a`,
		"%F %T GMT +5:30":               "2026-01-05 02:30:05 GMT +5:30",
		"%F %T (UTC +1)":                "2026-01-05 02:30:05 (UTC +1)",
		"%F %T UTC +10:00":              "2026-01-05 02:30:05 UTC +10:00",
		"%F %T UTC -5":                  "2026-01-05 02:30:05 UTC -5",
		"%F %T UTC +0200":               "2026-01-05 02:30:05 UTC +0200",
		// The time in front has no zone, and the rest names another one.
		"%T UTC %F %T":                "21:00:05 UTC 2026-01-05 02:30:05",
		"%F %T %TZ":                   "2026-01-05 02:30:05 21:00:05Z",
		"%FT%TZ %d":                   "2026-01-04T21:00:05Z 05",
		"%T GMT %z":                   "02:30:05 GMT +0530",
		"%T GMT+0530":                 "02:30:05 GMT+0530",
		"%T+00:30":                    "02:30:05+00:30",
		"%Y%m%d%H%M%S-00-a":           "20260105023005-00-a",
		"%s UTC":                      "1767560405 UTC",
		"%b %e %T %Y-%m-%dT%H:%M:%SZ": "Jan  5 02:30:05 2026-01-04T21:00:05Z",
		"%b %e %T host %FT%TZ":        "Jan  5 02:30:05 host 2026-01-04T21:00:05Z",
		"%H:%M:%S UTC+5":              "02:30:05 UTC+5",
		"%H:%M:%S GMT%:z":             "02:30:05 GMT+05:30",
		"%H:%M:%S %z":                 "02:30:05 +0530",
		"%H:%M:%S +00001":             "02:30:05 +00001",
		"%H:%M:%SZone":                "02:30:05Zone",
		"%H:%M:%S UTCP":               "02:30:05 UTCP",
		"%Y-%m-%d Z":                  "2026-01-05 Z",
	} {
		assert.Equal(t, want, g.renderDirectives(in, at), in)
	}
}

// TestFractionZoneAndEpochDirectives pins the directives that Go has no layout for, on a
// time outside UTC with a fraction that needs zero padding.
func TestFractionZoneAndEpochDirectives(t *testing.T) {
	at := time.Date(2026, time.March, 5, 14, 7, 9, 12_345_678, time.FixedZone("EST", -5*3600))
	g := &FileLogGenerator{logger: zaptest.NewLogger(t)}
	for in, want := range map[string]string{
		"%N":                   "012345678",
		"%3N":                  "012",
		"%6N":                  "012345",
		"%L":                   "012",
		"%f":                   "012345",
		"%S,%3N":               "09,012",
		"%S.%L":                "09.012",
		"%S.%f":                "09.012345",
		"%s":                   "1772737629",
		"%s.%N":                "1772737629.012345678",
		"t=%s.%6N d":           "t=1772737629.012345 d",
		"%S.%s":                "09.012345678",
		"%S,%s":                "09,012345678",
		"%T.%s":                "14:07:09.012345678",
		"%X,%s":                "14:07:09,012345678",
		"a,%s,b":               "a,1772737629,b",
		"v1.%s":                "v1.1772737629",
		"%S%:z":                "09-05:00",
		"TZ%:::z h":            "TZ-05 h",
		"%S.%3N%z":             "09.012-0500",
		"%Y %:z %Z":            "2026 -05:00 EST",
		"%::z %9N":             "%::z %9N",
		"50% of %svchost%":     "50% of %svchost%",
		"%NUMBER% %Nodes %N_1": "%NUMBER% %Nodes %N_1",
		"%Nx %3Nx":             "%Nx 012x",
		"a.%svchost":           "a.%svchost",
		"%%s %%3N %%:z":        "%s %3N %:z",
	} {
		assert.Equal(t, want, g.processTimestampsAt(in, at), in)
	}

	// The offset keeps the parts that are not zero.
	for offset, want := range map[int]string{
		0:                "+00 +00:00",
		5*3600 + 1800:    "+05:30 +05:30",
		-(3600*3 + 1800): "-03:30 -03:30",
		3600 + 60 + 1:    "+01:01:01 +01:01",
		-(9*3600 + 30):   "-09:00:30 -09:00",
	} {
		assert.Equal(t, want, g.renderDirectives("%:::z %:z", at.In(time.FixedZone("", offset))), "offset %d", offset)
	}
}

// TestCiscoMnemonicsStay pins that a message ID, which starts with a percent sign and
// often with a directive letter, is not read as a directive.
func TestCiscoMnemonicsStay(t *testing.T) {
	g := &FileLogGenerator{logger: zaptest.NewLogger(t)}
	at := time.Date(2026, time.March, 5, 14, 7, 9, 0, time.UTC)
	for _, id := range []string{
		"%ASA-4-113008:", "%FTD-5-430001:", "%SEC_LOGIN-SW1-5-LOGIN_SUCCESS:", "%SYS-SW1-6-LOGOUT:",
		"%ETHPORT-5-IF_UP:", "%HA_EM-6-LOG:", "%SFF8472-5-THRESHOLD_VIOLATION:", "%SYSLOG-3-X:",
		"%AUTHPRIV-3-SYSTEM_MSG:", "%RADIUS-3-RADIUS_ERROR:", "%VSHA_SYSLOG_CONFIG_I:",
		"%IP-4-DUPADDR:", "%PM-4-ERR_DISABLE:", "%IP-VRRP-6-STATECHANGE:", "%L2TP-3-CRITICAL:", "%L2-SPAN-6-SESSION_UP:",
	} {
		assert.Equal(t, "2026 "+id+" 14", g.renderDirectives("%Y "+id+" %H", at), id)
	}
}

// TestDatesAreNoMnemonics pins that a date with dashes, digits and letters around its
// directives is still rendered, and not taken for a message ID.
func TestDatesAreNoMnemonics(t *testing.T) {
	g := &FileLogGenerator{logger: zaptest.NewLogger(t)}
	at := time.Date(2026, time.March, 5, 14, 7, 9, 0, time.UTC)
	for format, want := range map[string]string{
		"%Y-%m-%d":              "2026-03-05",
		"%Y%m%d-%H%M%S":         "20260305-140709",
		"%d-%b-%Y":              "05-Mar-2026",
		"%YT%H-5-X":             "2026T14-5-X",
		"%Y-1-X":                "2026-1-X",
		"%YQ1-2026":             "2026Q1-2026",
		"%dTH-%b":               "05TH-Mar",
		"%Y-%m-%dT%H_%M_%S-0-A": "2026-03-05T14_07_09-0-A",
		"%H00-%M":               "1400-07",
		"%y%m%d-1-A":            "260305-1-A",
	} {
		assert.Equal(t, want, g.renderDirectives(format, at), format)
	}
}

// TestLibraryKeepsItsPercentSigns pins the lines whose text has two percent signs in a row,
// which filegen would make one: a message parameter of Windows, and an example of RFC 3164.
func TestLibraryKeepsItsPercentSigns(t *testing.T) {
	g := &FileLogGenerator{logger: zaptest.NewLogger(t)}
	for path, want := range map[string]string{
		"microsoft-windows/security_events.xml":   `<Data Name="FailureReason">%%2313</Data>`,
		"syslog_generic/rfc3164.log":              `%% It's time to make the do-nuts.  %%  Ingredients`,
		"syslog_generic/non_standard_formats.log": `%% It's time to make the do-nuts.  %%  Ingredients`,
	} {
		data, err := os.ReadFile(filepath.Join("embeddedlibrary", "data_library", path))
		require.NoError(t, err)
		assert.Contains(t, g.processTimestamps(string(data)), want, path)
	}
}

// TestLibraryOctetCounts pins that a line with a length in front (RFC 6587) has that length
// once its times are filled in.
func TestLibraryOctetCounts(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("embeddedlibrary", "data_library", "syslog_generic", "rfc5424_octet.log"))
	require.NoError(t, err)
	g := &FileLogGenerator{logger: zaptest.NewLogger(t)}
	for i, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		count, message, _ := strings.Cut(g.processTimestamps(line), " ")
		assert.Equal(t, strconv.Itoa(len(message)), count, "line %d", i+1)
	}
}

// TestLibraryLeavesNoDirective renders every line of the data library, so that a new
// file cannot bring in a directive that filegen does not know.
func TestLibraryLeavesNoDirective(t *testing.T) {
	// Text in library files that has a percent sign and is no directive: Cisco message
	// IDs, URL escapes and an SQL wildcard. Add to it only for such text.
	literal := regexp.MustCompile(`%[A-Z][A-Z0-9_]+(?:-[A-Z0-9_]+)*-[0-7]-|%VSHA_SYSLOG|%3C|%3E|%2F|%svchost%`)
	leftover := regexp.MustCompile(`%[-_0^#]*[0-9]*:*[A-Za-z]`)

	g := &FileLogGenerator{logger: zap.NewNop()}
	lines := 0
	fsys := os.DirFS(filepath.Join("embeddedlibrary", "data_library"))
	require.NoError(t, fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(data), "\n") {
			lines++
			out := g.processTimestamps(line)
			for _, text := range literal.FindAllString(line, -1) {
				assert.Contains(t, out, text, "%s:%d", path, i+1)
			}
			rest := literal.ReplaceAllString(out, "")
			assert.Empty(t, leftover.FindAllString(rest, -1), "%s:%d", path, i+1)
		}
		return nil
	}))
	require.Greater(t, lines, 1000, "the library was not read")
}

// TestWarnIfCollision pins that a bare-name source resolved to the library
// warns, with a hint, only when a same-named directory exists on disk.
func TestWarnIfCollision(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	g := &FileLogGenerator{logger: zap.New(core)}
	dir := t.TempDir()

	g.warnIfCollision(filepath.Join(dir, "missing"))
	require.Zero(t, logs.Len(), "no directory, no warning")

	g.warnIfCollision(dir)
	require.Equal(t, 1, logs.Len())
	assert.Contains(t, logs.All()[0].ContextMap()["hint"], "package:"+dir)
}

// TestPercentEscapeCoversEveryDirective pins that %% escapes the epoch
// directives and the multi-directive patterns too, not only the
// single-character directives.
func TestPercentEscapeCoversEveryDirective(t *testing.T) {
	g := &FileLogGenerator{logger: zaptest.NewLogger(t)}
	assert.Equal(t, "a %EPOCH_S b", g.processTimestamps("a %%EPOCH_S b"))
	assert.Equal(t, "%Y", g.processTimestamps("%%Y"))
	got := g.processTimestamps("x %%Y-%m-%dT%H:%M:%SZ y")
	assert.True(t, strings.HasPrefix(got, "x %Y-"), got)
	assert.NotContains(t, got, "%m", got)
}
