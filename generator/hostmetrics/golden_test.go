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
	}
	out, err := json.Marshal(points)
	require.NoError(t, err)
	sum := sha256.Sum256(out)
	require.Equal(t, "42ca48d89c394d89a4b83595a802f1909bdbad4b1f3ca484b926867f3996e2d2", hex.EncodeToString(sum[:]))
}
