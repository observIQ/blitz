package datagen

// RelationshipType is how one machine relates to another. The set is open: a
// graph keeps a type it does not know, and gives it no meaning.
type RelationshipType string

const (
	// DependsOn means that From needs To to work. It is the only type that a
	// failure spreads along, from To to From.
	DependsOn RelationshipType = "depends_on"
	// TalksTo means that From, the client, opens connections to To, the server,
	// in normal operation. Losing the server matters to the client only when
	// there is also a DependsOn.
	TalksTo RelationshipType = "talks_to"
	// ReplicatesTo means that To keeps a copy of From's data. Data that both can
	// change has one relationship each way.
	ReplicatesTo RelationshipType = "replicates_to"
	// BacksUpTo means that To stores the backups of From.
	BacksUpTo RelationshipType = "backs_up_to"
)

// Requirements that a DependsOn can be about. The set is open. A load balancer
// has one for each pool, "pool/<application>/<tier>".
const (
	RequirementDirectory     = "directory"      // the domain: DNS and sign-in
	RequirementDatabase      = "database"       // the program's database
	RequirementCache         = "cache"          // the program's cache
	RequirementBackend       = "backend"        // the program behind a web server
	RequirementStorage       = "storage"        // the array that holds the data
	RequirementObjectStorage = "object_storage" // the store the program keeps files in
	// What a machine needs of itself. No Relationship has these, only a Consequence.
	RequirementPower      = "power"      // enough power supplies with power
	RequirementComponents = "components" // a processor, memory module, disk and controller that works
	RequirementPort       = "port"       // a network port that works

	RequirementNetwork = "network" // the switch to the rest of the network
	RequirementWAN     = "wan"     // the VPN gateway at the other end of the WAN
	RequirementCluster = "cluster" // enough of the other nodes of the cluster

	requirementPool = "pool/"
)

// FailureEffect is what an unmet requirement does to the one that has it.
type FailureEffect string

const (
	// EffectDown stops it, so that what depends on it loses it too.
	EffectDown FailureEffect = "down"
	// EffectDegraded costs it a function. It still serves what depends on it.
	EffectDegraded FailureEffect = "degraded"
)

// Endpoint is a machine, or software on it.
type Endpoint struct {
	MachineID string // references Machine.ID
	// Software is an ApplicationIdentity.Name on the machine, or a
	// ServiceIdentity.Name when it has no such application. Empty means the
	// machine as a whole.
	Software string
}

// MaxFactor is the most that something can multiply how often the records of an
// Endpoint come, or how long its work takes. More makes no sense for a machine, and
// would let a generator send without a pause.
const MaxFactor = 1000

// Relationship is a typed, directed relationship between two machines, or
// between software on the same one.
type Relationship struct {
	Type RelationshipType
	From Endpoint
	To   Endpoint

	// The next four belong to a DependsOn. Those with the same From and
	// Requirement are alternatives: the requirement is met while at least Needed
	// of their targets work. Different requirements must each be met.
	Requirement string
	Needed      int
	Effect      FailureEffect // of the requirement not being met
	// Standby marks a target that is used only when the others have failed, so not
	// all of them can be one. It counts as working all the same.
	Standby bool

	// The conversation that the relationship takes. An empty Protocol means that
	// there is none, or none that is documented. Port is where the server
	// listens, and Transport is "tcp" or "udp". Both go with a Protocol.
	Protocol  string
	Transport string
	Port      int
	// OpenedByTarget means that To is the client and From the server. A standby
	// database fetches changes this way. Not for a TalksTo, which starts at the
	// client.
	OpenedByTarget bool
}
