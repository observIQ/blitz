package traffic

import (
	"time"

	"github.com/observiq/blitz/internal/datagen"
)

// shape is what the connections of a protocol look like.
//
// What has a source names it. Everything else is an assumption, chosen so that a
// small fleet shows some traffic of every kind within minutes.
type shape struct {
	// perHour is how many exchanges, a request and its response, a client begins
	// when no generator's rate tells.
	perHour int64
	// follows means that the rate of a generator for the client or the server
	// tells it instead.
	follows bool
	// lasting is how many connections stay open and carry the exchanges, each for
	// life. With 0, every exchange has a connection of its own.
	lasting int
	life    time.Duration
	// request and response are the payloads.
	request, response size
	web               bool // the response is a web object
	// duration is that of a connection for one exchange, in microseconds.
	duration size
	mapped   bool // the client asks the port mapper for the port first
	peer     bool // both ends use the server's port
	clock    bool // the client's clock decides when
	burst    size // how uneven the exchanges are from one window to the next
}

// The spread of a lognormal distribution is that of its logarithm to base 2, in
// fixed point: sigma / ln 2 * 65536.
var (
	// flowSize has a median of 1 KB, and 80% are smaller than 10 KB. The median
	// is that of Roy et al., "Inside the Social Network's (Datacenter) Network",
	// SIGCOMM 2015, section 5.1 and figure 6. The 80% are in Benson et al.,
	// "Network Traffic Characteristics of Data Centers in the Wild", IMC 2010,
	// section 5.1 and figure 4(a).
	flowSize = size{1000, 258679}
	// flowDuration has a median of half a second, and 80% are shorter than 11 s.
	// Roy et al. give "less than a second" for the median (figure 7), and Benson
	// et al. the 80% (figure 4(b)).
	flowDuration = size{500_000, 347250}
	// uneven has a mean of 1 for sigma 0.8. Benson et al. found that lognormal
	// distributions fit the on and off periods and the arrivals best in most of
	// their data centers (table 2). They give no parameters, so 0.8 is assumed.
	uneven = size{47589, 75639}
	// bulk is for jobs that move data in turns: a mean of 1 for sigma 1.5.
	bulk = size{21276, 141822}

	small = size{300, 47274} // sigma 0.5
	block = size{16_000, 94548}
	quick = size{2_000, 94548} // microseconds
)

// pool is how programs keep connections to a database: 10 of them, for half an
// hour each, as HikariCP does by default (maximumPoolSize and maxLifetime).
func pool(perHour int64) shape {
	return shape{perHour: perHour, follows: true, lasting: 10, life: 30 * time.Minute, request: small, response: flowSize, burst: uneven}
}

const always = 1 << 62 // a lifetime that no run reaches the end of

var (
	// stream is one connection that a copy of the data goes over, from the server
	// to the client. outgoing goes the other way.
	stream   = shape{perHour: 3600, lasting: 1, life: always, request: size{60, 0}, response: block, burst: uneven}
	outgoing = shape{perHour: 3600, lasting: 1, life: always, request: block, response: size{60, 0}, burst: uneven}

	web     = shape{perHour: 360, follows: true, request: small, web: true, duration: flowDuration, burst: uneven}
	backend = shape{perHour: 360, follows: true, request: small, response: flowSize, duration: flowDuration, burst: uneven}
	other   = shape{perHour: 60, request: small, response: flowSize, duration: flowDuration, burst: uneven}

	shapes = map[string]shape{
		"tds": pool(3600), "postgresql": pool(3600), "mysql": pool(3600), "tns": pool(3600), "drda": pool(3600), "resp": pool(7200),
		"https": web,
		"http":  backend,
		"dns":   {perHour: 360, request: size{40, 16384}, response: size{120, 47274}, duration: quick, burst: uneven},
		"ntp":   {clock: true, request: size{48, 0}, response: size{48, 0}, duration: quick},
		// A ticket holds for hours, so a machine rarely asks.
		"kerberos": {perHour: 6, request: size{1500, 16384}, response: size{1500, 16384}, duration: quick, burst: uneven},
		"ldap":     {perHour: 60, request: small, response: flowSize, duration: quick, burst: uneven},
		"smb":      {perHour: 6, request: small, response: size{8000, 94548}, duration: quick, burst: uneven},
		"msrpc":    {perHour: 12, request: small, response: size{4000, 94548}, duration: quick, mapped: true, burst: uneven},
		"iscsi":    {perHour: 36_000, lasting: 1, life: always, request: block, response: block, burst: uneven},
		"ipsec":    {perHour: 1800, lasting: 1, life: always, request: small, response: small, peer: true, burst: uneven},

		"3par-rcopy": outgoing,
	}
)

// shapeOf returns the shape of the conversation r.
func shapeOf(r datagen.Relationship, server datagen.Machine) shape {
	backup := server.Kind == datagen.KindBackupAppliance || server.Kind == datagen.KindStorageSystem
	switch s, ok := shapes[r.Protocol]; {
	case (r.Protocol == "smb" || r.Protocol == "nfs") && backup:
		return shape{perHour: 360, lasting: 1, life: always, request: size{250_000, 94548}, response: small, burst: bulk}
	case ok && s.life != always && s.lasting > 0 && r.From.Software == r.To.Software:
		return stream // a standby database fetches the changes
	case ok:
		return s
	default:
		return other
	}
}
