// Package catalog provides the event definition registry for the Windows Event Log generator.
// It defines event types, machine roles, and channel-based selection logic used to generate
// realistic Windows Event Log entries across all supported channels and event IDs.
package catalog

import (
	"fmt"
	"math/rand"
	"slices"
	"sort"
	"sync"
	"time"
)

// MachineRole represents the role of the simulated machine, which controls
// which event definitions are eligible for generation.
type MachineRole string

const (
	// RoleWorkstation is a standard desktop. All events with MinRole=RoleWorkstation are eligible.
	RoleWorkstation MachineRole = "workstation"
	// RoleMember is a member server. Events with MinRole <= RoleMember are eligible.
	RoleMember MachineRole = "member"
	// RoleDC is a Domain Controller. All events are eligible.
	RoleDC MachineRole = "dc"
)

// roleLevel maps each role to a numeric level for comparison.
// Higher level includes all lower levels.
var roleLevel = map[MachineRole]int{
	RoleWorkstation: 0,
	RoleMember:      1,
	RoleDC:          2,
}

// Includes returns true if the machine role includes the given minimum role.
// A DC includes all roles, a member includes member and workstation, etc.
func (r MachineRole) Includes(minRole MachineRole) bool {
	return roleLevel[r] >= roleLevel[minRole]
}

// EventLevel represents the severity level of a Windows Event.
type EventLevel int

const (
	LevelLogAlways   EventLevel = 0 // Used by Security audit events
	LevelCritical    EventLevel = 1
	LevelError       EventLevel = 2
	LevelWarning     EventLevel = 3
	LevelInformation EventLevel = 4
	LevelVerbose     EventLevel = 5
)

// String returns the human-readable name for the event level.
func (l EventLevel) String() string {
	switch l {
	case LevelLogAlways:
		return "LogAlways"
	case LevelCritical:
		return "Critical"
	case LevelError:
		return "Error"
	case LevelWarning:
		return "Warning"
	case LevelInformation:
		return "Information"
	case LevelVerbose:
		return "Verbose"
	default:
		return fmt.Sprintf("Unknown(%d)", l)
	}
}

// EventDataField is an ordered key-value pair in an event's EventData section.
type EventDataField struct {
	Name  string
	Value string
}

// GenerateOpts carries contextual data for event field generation.
type GenerateOpts struct {
	// Computer is the host's short (NetBIOS) name, used in event payloads.
	Computer string
	// FQDN is the host's DNS name, written in the <Computer> element when the
	// host is domain-joined. Empty for a workgroup host, which writes Computer.
	FQDN string
	// DomainName is the domain of the users: the NetBIOS name of the host's domain,
	// or the host's own name when it is in none, since its users are local then.
	DomainName string
	// DNSDomain is the DNS name of the host's domain, which principal names, distinguished
	// names and Kerberos use. Empty derives it from DomainName.
	DNSDomain string
	// Workgroup is the workgroup of a host that is in no domain, which it writes as
	// the domain of its computer account. Empty for a domain-joined host.
	Workgroup string
	Role      MachineRole
	Usernames []string
	IPs       []string
	Hostnames []string
	State     *StateTracker
	// Time is the time of the event, for the data that repeats it.
	Time time.Time
	// Uptime tells how long the host has been up. Nil means that it has just booted.
	Uptime func() time.Duration
}

// SystemTime writes a time as Windows does in SystemTime: in UTC, and in steps of 100 ns.
func SystemTime(t time.Time) string {
	return t.UTC().Truncate(100 * time.Nanosecond).Format("2006-01-02T15:04:05.000000000Z")
}

// sysmonTime writes a time as Sysmon does in UtcTime.
func sysmonTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05.000") }

// choose draws one of choices, which on a host in no domain are only those that need
// none.
func (o *GenerateOpts) choose(r *rand.Rand, choices []string, needDomain ...string) string {
	return chooseIf(r, choices, o.Workgroup == "", needDomain...)
}

// chooseIf draws one of choices, without the special ones unless this host has them.
func chooseIf(r *rand.Rand, choices []string, hasSpecial bool, special ...string) string {
	if !hasSpecial {
		choices = slices.DeleteFunc(slices.Clone(choices), func(c string) bool { return slices.Contains(special, c) })
	}
	return choices[r.Intn(len(choices))] // #nosec G404
}

// logonGUID is what ties a logon to the ticket that a domain controller logged. It is
// all zeros without one.
func (o *GenerateOpts) logonGUID(r *rand.Rand) string {
	if o.Workgroup != "" {
		return noGUID
	}
	return RandomGUID(r)
}

// EventDefinition defines how to generate a specific Windows Event type.
type EventDefinition struct {
	Channel      string
	EventID      int
	Version      int
	Level        EventLevel
	Provider     string
	ProviderGUID string
	Task         int
	TaskName     string
	Opcode       int
	OpcodeName   string
	// TaskOf tells the task from the fields, for a Security event that belongs to
	// several audit subcategories. Without it, the task is Task.
	TaskOf   func(data []EventDataField) int
	Keywords uint64 // those of a success, when Failed is set
	// KeywordNames are the names of Keywords.
	KeywordNames []string
	// Failed tells from the fields that an event is a failure. An event that one
	// definition generates with both results needs it.
	Failed func(data []EventDataField) bool

	// UserData is the element that holds the fields, and UserDataNamespace its
	// namespace, for an event that has them in <UserData> and not in <EventData>.
	UserData, UserDataNamespace string

	// MinRole is the minimum machine role required for this event to be eligible.
	MinRole MachineRole

	// NeedsDomain is set for an event that no host outside of a domain logs. Those
	// of a domain controller need one anyway.
	NeedsDomain bool

	// Generate produces randomized EventData fields and a rendered message.
	Generate func(r *rand.Rand, opts *GenerateOpts) ([]EventDataField, string)
}

// Result returns the keywords of an event with these fields, and their names.
func (d *EventDefinition) Result(data []EventDataField) (uint64, []string) {
	if d.Failed != nil && d.Failed(data) {
		return keywordsAuditFailure, keywordNames(keywordsAuditFailure)
	}
	return d.Keywords, d.KeywordNames
}

// Category returns the task of an event with these fields, and its name.
func (d *EventDefinition) Category(data []EventDataField) (int, string) {
	if d.TaskOf == nil {
		return d.Task, d.TaskName
	}
	task := d.TaskOf(data)
	return task, auditSubcategories[task]
}

// globalDefinitions holds all registered event definitions.
// Populated by init() functions in channel-specific files.
var globalDefinitions []*EventDefinition

// Register adds an event definition to the global catalog.
// Called from init() functions in channel-specific files.
func Register(def EventDefinition) {
	globalDefinitions = append(globalDefinitions, &def)
}

// Registry maps channel names to their event definitions, filtered by role.
type Registry struct {
	channels map[string][]*EventDefinition
	// flattened is a pre-computed slice of all definitions for random selection.
	flattened []*EventDefinition
}

// DefaultRegistry returns a new registry populated with all registered event
// definitions that are eligible for the given machine role.
func DefaultRegistry(role MachineRole) *Registry {
	r := &Registry{
		channels: make(map[string][]*EventDefinition),
	}
	for _, def := range globalDefinitions {
		if role.Includes(def.MinRole) {
			r.channels[def.Channel] = append(r.channels[def.Channel], def)
		}
	}
	r.buildFlattened()
	return r
}

// WithoutDomain returns a new registry with only the events that a host in no
// domain can log.
func (r *Registry) WithoutDomain() *Registry {
	local := &Registry{
		channels: make(map[string][]*EventDefinition),
	}
	for ch, defs := range r.channels {
		for _, def := range defs {
			if !def.NeedsDomain && def.MinRole != RoleDC {
				local.channels[ch] = append(local.channels[ch], def)
			}
		}
	}
	local.buildFlattened()
	return local
}

// Channels returns the sorted list of channel names in the registry.
func (r *Registry) Channels() []string {
	names := make([]string, 0, len(r.channels))
	for ch := range r.channels {
		names = append(names, ch)
	}
	sort.Strings(names)
	return names
}

// EventsForChannel returns the event definitions registered for a channel.
// Returns nil if the channel is not in the registry.
func (r *Registry) EventsForChannel(channel string) []*EventDefinition {
	return r.channels[channel]
}

// FilterChannels returns a new registry containing only the specified channels.
// If channels is nil or empty, the original registry is returned unchanged.
func (r *Registry) FilterChannels(channels []string) *Registry {
	if len(channels) == 0 {
		return r
	}
	wanted := make(map[string]bool, len(channels))
	for _, ch := range channels {
		wanted[ch] = true
	}
	filtered := &Registry{
		channels: make(map[string][]*EventDefinition),
	}
	for ch, defs := range r.channels {
		if wanted[ch] {
			filtered.channels[ch] = defs
		}
	}
	filtered.buildFlattened()
	return filtered
}

// RandomEvent returns a uniformly random event definition from the registry.
// Returns nil if the registry is empty.
func (r *Registry) RandomEvent(rng *rand.Rand) *EventDefinition {
	if len(r.flattened) == 0 {
		return nil
	}
	return r.flattened[rng.Intn(len(r.flattened))] // #nosec G404
}

// buildFlattened pre-computes the flat slice of all definitions for random selection.
func (r *Registry) buildFlattened() {
	r.flattened = nil
	for _, defs := range r.channels {
		r.flattened = append(r.flattened, defs...)
	}
}

// LogonSession represents an active logon session tracked by the StateTracker.
type LogonSession struct {
	LogonID    string
	Username   string
	DomainName string

	// The SID of the user, the type of the logon, and the number of the desktop session.
	// They are empty when they are not known.
	sid, logonType, number string
	// What happened in it: whether its token is elevated, 4672 has listed its privileges,
	// and the user is logging off.
	elevated, listed, leaving bool
}

// TrackedProcess represents a running process tracked by the StateTracker.
type TrackedProcess struct {
	ProcessID   string
	ProcessName string
	Username    string

	// The SID and the session of the user, or empty when they are not known.
	sid, logonID string
}

// openHandle is an open handle to an object, with the subject and the program that opened
// it.
type openHandle struct {
	subject       []EventDataField
	object        object
	use           objectUse
	id, processID string
	deleted       bool
}

// isLike tells whether other is open to the same object for the same use.
func (h *openHandle) isLike(other *openHandle) bool {
	return other.object.name == h.object.name && other.use.asked.bits() == h.use.asked.bits() && other.deleted == h.deleted
}

// ticket is a ticket-granting ticket that the domain controller gave to a user.
type ticket struct{ hash, user, address, encryption string }

// StateTracker maintains simulated machine state for correlated events.
// For example, logon events (4624) create sessions, and logoff events (4634)
// pick from active sessions. Thread-safe with bounded memory.
type StateTracker struct {
	// Rebooted returns when the machine last rebooted, or zero when it has not. That
	// ends every session and process. Nil means never. Set it before the first use.
	Rebooted func() time.Time

	mu         sync.Mutex
	ended      time.Time // the last reboot that has ended them
	rng        *rand.Rand
	maxEntries int

	logonSessions map[string]*LogonSession
	processes     map[string]*TrackedProcess
	handles       map[string]*openHandle
	tickets       map[string]*ticket
}

// NewStateTracker creates a new StateTracker with the given max entries per type.
func NewStateTracker(maxEntries int) *StateTracker {
	return &StateTracker{
		rng:           rand.New(rand.NewSource(0)), // #nosec G404
		maxEntries:    maxEntries,
		logonSessions: make(map[string]*LogonSession),
		processes:     make(map[string]*TrackedProcess),
		handles:       make(map[string]*openHandle),
		tickets:       make(map[string]*ticket),
	}
}

// lock locks s, and forgets what a reboot has ended. Every method looks at the reboot
// while it has the lock, so none can bring something back from before it.
func (s *StateTracker) lock() {
	s.mu.Lock()
	if s.Rebooted == nil {
		return
	}
	if at := s.Rebooted(); at.After(s.ended) {
		s.ended = at
		clear(s.logonSessions)
		clear(s.processes)
		clear(s.handles)
		clear(s.tickets)
	}
}

// AddLogonSession records a new active logon session.
// If the tracker is at capacity, an existing session is evicted.
func (s *StateTracker) AddLogonSession(logonID, username, domain string) {
	s.addLogonSession(LogonSession{LogonID: logonID, Username: username, DomainName: domain})
}

func (s *StateTracker) addLogonSession(session LogonSession) {
	s.lock()
	defer s.mu.Unlock()
	add(s.logonSessions, session.LogonID, session, s.maxEntries)
}

// useLogonSession returns a session that fits, after then has noted what happens in it.
func (s *StateTracker) useLogonSession(fits func(*LogonSession) bool, then func(*LogonSession)) (LogonSession, bool) {
	s.lock()
	defer s.mu.Unlock()
	return use(s.logonSessions, fits, then)
}

// leaveLogonSession returns a session that fits, whose user begins to log off. Some others
// stay, which later events can be about.
func (s *StateTracker) leaveLogonSession(fits func(*LogonSession) bool) (LogonSession, bool) {
	s.lock()
	defer s.mu.Unlock()
	if !enough(s.logonSessions, fits) {
		return LogonSession{}, false
	}
	return use(s.logonSessions, fits, func(s *LogonSession) { s.leaving = true })
}

// endLogonSession returns a session that fits and ends it.
func (s *StateTracker) endLogonSession(fits func(*LogonSession) bool) (LogonSession, bool) {
	s.lock()
	defer s.mu.Unlock()
	return end(s.logonSessions, fits)
}

// PickLogonSession returns a random active logon session without removing it.
// Returns false if no sessions are active.
func (s *StateTracker) PickLogonSession() (LogonSession, bool) {
	s.lock()
	defer s.mu.Unlock()

	if len(s.logonSessions) == 0 {
		return LogonSession{}, false
	}

	idx := s.rng.Intn(len(s.logonSessions)) // #nosec G404
	i := 0
	for _, session := range s.logonSessions {
		if i == idx {
			return *session, true
		}
		i++
	}
	return LogonSession{}, false
}

// RemoveLogonSession removes a logon session by ID.
func (s *StateTracker) RemoveLogonSession(logonID string) {
	s.lock()
	defer s.mu.Unlock()
	delete(s.logonSessions, logonID)
}

// LogonSessionCount returns the number of active logon sessions.
func (s *StateTracker) LogonSessionCount() int {
	s.lock()
	defer s.mu.Unlock()
	return len(s.logonSessions)
}

// AddProcess records a new running process.
// If the tracker is at capacity, an existing process is evicted.
func (s *StateTracker) AddProcess(processID, processName, username string) {
	s.addProcess(TrackedProcess{ProcessID: processID, ProcessName: processName, Username: username})
}

func (s *StateTracker) addProcess(p TrackedProcess) {
	s.lock()
	defer s.mu.Unlock()

	add(s.processes, p.ProcessID, p, s.maxEntries)
}

// endProcess returns a process and ends it.
func (s *StateTracker) endProcess() (TrackedProcess, bool) {
	s.lock()
	defer s.mu.Unlock()
	return end(s.processes, func(*TrackedProcess) bool { return true })
}

// addHandle records an open handle. Only handles to files are ever closed, so one to
// something else takes the place of another like it when there are enough.
func (s *StateTracker) addHandle(h openHandle) {
	s.lock()
	defer s.mu.Unlock()
	if h.object.kind != "File" && enough(s.handles, h.isLike) {
		end(s.handles, h.isLike)
	}
	add(s.handles, h.processID+" "+h.id, h, s.maxEntries)
}

// useHandle returns an open handle that is like h.
func (s *StateTracker) useHandle(h openHandle) (openHandle, bool) {
	s.lock()
	defer s.mu.Unlock()
	return use(s.handles, h.isLike, func(*openHandle) {})
}

// deleteByHandle returns an open handle that is like h, and deletes its object. Some others
// stay, which later events can be about.
func (s *StateTracker) deleteByHandle(h openHandle) (openHandle, bool) {
	s.lock()
	defer s.mu.Unlock()
	if !enough(s.handles, h.isLike) {
		return openHandle{}, false
	}
	return use(s.handles, h.isLike, func(h *openHandle) { h.deleted = true })
}

// closeHandle returns an open handle that is like h and closes it. Whoever opens an object to
// delete it does that first. Of the others some stay, which later events can be about.
func (s *StateTracker) closeHandle(h openHandle) (openHandle, bool) {
	s.lock()
	defer s.mu.Unlock()
	h.deleted = h.use.deletes()
	if !h.deleted && !enough(s.handles, h.isLike) {
		return openHandle{}, false
	}
	return end(s.handles, h.isLike)
}

func (s *StateTracker) addTicket(t ticket) {
	s.lock()
	defer s.mu.Unlock()
	add(s.tickets, t.hash, t, s.maxEntries)
}

// pickTicket returns a ticket-granting ticket that the controller gave out.
func (s *StateTracker) pickTicket() (ticket, bool) {
	s.lock()
	defer s.mu.Unlock()
	return use(s.tickets, func(*ticket) bool { return true }, func(*ticket) {})
}

// PickProcess returns a random running process without removing it.
// Returns false if no processes are tracked.
func (s *StateTracker) PickProcess() (TrackedProcess, bool) {
	s.lock()
	defer s.mu.Unlock()

	if len(s.processes) == 0 {
		return TrackedProcess{}, false
	}

	idx := s.rng.Intn(len(s.processes)) // #nosec G404
	i := 0
	for _, proc := range s.processes {
		if i == idx {
			return *proc, true
		}
		i++
	}
	return TrackedProcess{}, false
}

// RemoveProcess removes a tracked process by ID.
func (s *StateTracker) RemoveProcess(processID string) {
	s.lock()
	defer s.mu.Unlock()
	delete(s.processes, processID)
}

// The functions below work on the maps of a StateTracker, whose lock the caller holds. Go
// starts at a random entry of a map, so they take any that fits. They read the whole map when
// none does.

// enough tells whether so many entries fit that one of them can go.
func enough[T any](m map[string]*T, fits func(*T) bool) bool {
	const stay = 2 // so that they are not always the same one
	n := 0
	for _, e := range m {
		if fits(e) {
			n++
		}
		if n > stay {
			return true
		}
	}
	return false
}

// add puts an entry in m, and drops another one when m is full.
func add[T any](m map[string]*T, id string, entry T, limit int) {
	if _, ok := m[id]; !ok && len(m) >= limit {
		for other := range m {
			delete(m, other)
			break
		}
	}
	m[id] = &entry
}

// use returns an entry that fits, after then has changed it.
func use[T any](m map[string]*T, fits func(*T) bool, then func(*T)) (entry T, ok bool) {
	for _, e := range m {
		if fits(e) {
			then(e)
			return *e, true
		}
	}
	return entry, false
}

// end returns an entry that fits, and removes it.
func end[T any](m map[string]*T, fits func(*T) bool) (entry T, ok bool) {
	for id, e := range m {
		if fits(e) {
			delete(m, id)
			return *e, true
		}
	}
	return entry, false
}
