package hostmetrics

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/rand"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestSeededScrapesAreUnchanged pins the values a seed gives without the
// process scraper, over a few scrapes of all the other scrapers.
func TestSeededScrapesAreUnchanged(t *testing.T) {
	cons := &mockMetricConsumer{}
	g, err := New(baseCfg(t, cons))
	require.NoError(t, err)
	r := rand.New(rand.NewSource(42))
	for range 3 {
		g.scrape(r)
	}
	points := cons.Snapshot()
	for i := range points {
		points[i].Metadata.Timestamp = time.Time{}
		// These change with every update of the OS releases.
		for _, key := range []string{"os.name", "os.version", "os.build_id", "os.description"} {
			delete(points[i].Metadata.Resource, key)
		}
	}
	out, err := json.Marshal(points)
	require.NoError(t, err)
	sum := sha256.Sum256(out)
	require.Equal(t, "e45cee18d05b89dd80b309ad4aaf87839ee1d0ea3a9dba7701ee4fdd87862760", hex.EncodeToString(sum[:]))
}
