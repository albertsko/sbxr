package idle

import "time"

//go:generate -command enumer go tool enumer -linecomment -json -output=enums_enumer.go
//go:generate enumer -type=Kind,Reason,Lifecycle,Phase,Event,Effect,AttemptOutcome,ContinuityKind

// MaxPendingWakeClients is the per-host limit for clients awaiting one wake attempt.
const MaxPendingWakeClients = 128

// Kind identifies one fixed activity reason.
type Kind uint8

const (
	KindDockerConnections      Kind = iota // docker_connections
	KindGuestDockerConnections             // guest_docker_connections
	KindContainers                         // containers
	KindBuilds                             // builds
	KindBuildKitSessions                   // buildkit_sessions
	KindExec                               // exec
	KindAttach                             // attach
	KindPublishedTCP                       // published_tcp
	KindPublishedUDP                       // published_udp
	KindEgressTCP                          // egress_tcp
	KindEgressUDP                          // egress_udp
	KindDNSQueries                         // dns_queries
	KindHostShell                          // host_shell
	KindHostRPC                            // host_rpc
)

// Reason is a finite explanation for an idle or lifecycle state.
type Reason uint8

const (
	ReasonNone               Reason = iota // none
	ReasonNotReady                         // not_ready
	ReasonHostIncomplete                   // host_incomplete
	ReasonGuestUnavailable                 // guest_unavailable
	ReasonGuestUnsupported                 // guest_unsupported
	ReasonGuestStale                       // guest_stale
	ReasonGuestIncomplete                  // guest_incomplete
	ReasonIdentityMismatch                 // identity_mismatch
	ReasonSequenceRegression               // sequence_regression
	ReasonCounterOverflow                  // counter_overflow
	ReasonSuspended                        // suspended
	ReasonContinuityGap                    // continuity_gap
	ReasonActivityChanged                  // activity_changed
	ReasonConfigChanged                    // config_changed
	ReasonFenceRejected                    // fence_rejected
	ReasonStopFailed                       // stop_failed
	ReasonWakeFailed                       // wake_failed
	ReasonWakeTimeout                      // wake_timeout
	ReasonQueueFull                        // queue_full
	ReasonCooldown                         // cooldown
)

// Lifecycle identifies the VM process transition independently of idle phase.
type Lifecycle uint8

const (
	LifecycleOff      Lifecycle = iota // off
	LifecycleRunning                   // running
	LifecycleStopping                  // stopping
	LifecycleWaking                    // waking
)

// Phase identifies the current idle proof state.
type Phase uint8

const (
	PhaseOff       Phase = iota // off
	PhaseDisabled               // disabled
	PhaseUnknown                // unknown
	PhaseBusy                   // busy
	PhaseCountdown              // countdown
)

// Event identifies one pure lifecycle-model input.
type Event uint8

const (
	EventRuntimeReady        Event = iota // runtime_ready
	EventRuntimeOff                       // runtime_off
	EventHostSnapshot                     // host_snapshot
	EventGuestSnapshot                    // guest_snapshot
	EventTimeoutChanged                   // timeout_changed
	EventTimerFired                       // timer_fired
	EventContinuity                       // continuity
	EventFencePrepared                    // fence_prepared
	EventStopIntentPersisted              // stop_intent_persisted
	EventStopFinished                     // stop_finished
	EventWakeStarted                      // wake_started
	EventWakeFinished                     // wake_finished
	EventWakeIntentPersisted              // wake_intent_persisted
	EventStopAbortFinished                // stop_abort_finished
)

// Effect tells the coordinator which operation to perform outside its lock.
type Effect uint8

const (
	EffectNone            Effect = iota // none
	EffectPrepareIdleStop               // prepare_idle_stop
	EffectAbortIdleStop                 // abort_idle_stop
	EffectPersistIdleStop               // persist_idle_stop
	EffectCommitIdleStop                // commit_idle_stop
	EffectReconcileStop                 // reconcile_stop
	EffectStartWake                     // start_wake
	EffectPersistWake                   // persist_wake
	EffectReconcileWake                 // reconcile_wake
)

// AttemptOutcome is the bounded terminal result of one shared wake.
type AttemptOutcome uint8

const (
	AttemptOutcomeNone     AttemptOutcome = iota // none
	AttemptOutcomeReady                          // ready
	AttemptOutcomeFailed                         // failed
	AttemptOutcomeTimedOut                       // timed_out
)

// ContinuityKind identifies a physical-host continuity change.
type ContinuityKind uint8

const (
	ContinuitySuspend         ContinuityKind = iota // suspend
	ContinuityResume                                // resume
	ContinuityGap                                   // gap
	ContinuityCoverageLost                          // coverage_lost
	ContinuityResolverChanged                       // resolver_changed
)

// RuntimeEpoch identifies one host VM runtime and scopes all admission leases.
type RuntimeEpoch uint64

// ObserverEpoch identifies one uninterrupted guest observer incarnation.
type ObserverEpoch uint64

// ResolverGeneration identifies one effective physical-host resolver configuration.
type ResolverGeneration uint64

// ConfigRevision identifies one committed effective host configuration.
type ConfigRevision uint64

// MutationSequence advances for every activity admission and release.
type MutationSequence uint64

// TimerEpoch invalidates callbacks from an older idle countdown.
type TimerEpoch uint64

// TransitionID identifies one stop or wake transition.
type TransitionID uint64

// ActivityCounts contains the complete fixed activity vector.
//
// Counts describe overlapping reasons. They must not be summed to infer a
// number of unique users.
type ActivityCounts struct {
	DockerConnections      uint32 `json:"docker_connections"`
	GuestDockerConnections uint32 `json:"guest_docker_connections"`
	Containers             uint32 `json:"containers"`
	Builds                 uint32 `json:"builds"`
	BuildKitSessions       uint32 `json:"buildkit_sessions"`
	Exec                   uint32 `json:"exec"`
	Attach                 uint32 `json:"attach"`
	PublishedTCP           uint32 `json:"published_tcp"`
	PublishedUDP           uint32 `json:"published_udp"`
	EgressTCP              uint32 `json:"egress_tcp"`
	EgressUDP              uint32 `json:"egress_udp"`
	DNSQueries             uint32 `json:"dns_queries"`
	HostShell              uint32 `json:"host_shell"`
	HostRPC                uint32 `json:"host_rpc"`
}

// Activity is one nonzero activity kind and count.
type Activity struct {
	Kind  Kind   `json:"kind"`
	Count uint32 `json:"count"`
}

// AdmissionSnapshot is one coherent host activity and admission-lock snapshot.
type AdmissionSnapshot struct {
	RuntimeEpoch RuntimeEpoch
	Sequence     MutationSequence
	Counts       ActivityCounts
	Accepting    bool
	Complete     bool
	Reason       Reason
}

// ActivitySnapshot is one coherent guest activity observation.
type ActivitySnapshot struct {
	RuntimeEpoch  RuntimeEpoch
	BootID        string
	ObserverEpoch ObserverEpoch
	Sequence      MutationSequence
	Counts        ActivityCounts
	Complete      bool
	Reason        Reason
	ReceivedAt    time.Time
}

// PrepareRequest binds guest preparation to the host candidate checked under the admission lock.
type PrepareRequest struct {
	TransitionID   TransitionID
	RuntimeEpoch   RuntimeEpoch
	BootID         string
	ObserverEpoch  ObserverEpoch
	GuestSequence  MutationSequence
	HostSequence   MutationSequence
	ConfigRevision ConfigRevision
}

// Fence is an opaque, one-use guest idle-stop capability.
type Fence struct {
	Token         string
	TransitionID  TransitionID
	RuntimeEpoch  RuntimeEpoch
	BootID        string
	ObserverEpoch ObserverEpoch
	GuestSequence MutationSequence
	Deadline      time.Time
}

// ContinuityEvent is a timestamped physical-host continuity input.
type ContinuityEvent struct {
	Kind               ContinuityKind
	At                 time.Time
	ResolverGeneration ResolverGeneration
}

// AttemptResult is the immutable result shared by every follower of one wake.
type AttemptResult struct {
	TransitionID TransitionID
	Outcome      AttemptOutcome
	Reason       Reason
	StartedAt    time.Time
	FinishedAt   time.Time
}

// StatusSnapshot is the immutable cached status returned without guest I/O.
type StatusSnapshot struct {
	Lifecycle          Lifecycle
	Phase              Phase
	Reason             Reason
	RuntimeEpoch       RuntimeEpoch
	Counts             ActivityCounts
	QuietSince         time.Time
	Deadline           time.Time
	LastWakeAt         time.Time
	LastWakeDuration   time.Duration
	LastWakeOutcome    AttemptOutcome
	LastWakeTransition TransitionID
}

// LifecycleState is the complete pure transition state.
type LifecycleState struct {
	Lifecycle           Lifecycle
	Phase               Phase
	Reason              Reason
	RuntimeEpoch        RuntimeEpoch
	LastRuntimeEpoch    RuntimeEpoch
	ResolverGeneration  ResolverGeneration
	Host                AdmissionSnapshot
	Guest               ActivitySnapshot
	Timeout             time.Duration
	ConfigRevision      ConfigRevision
	QuietSince          time.Time
	Deadline            time.Time
	TimerEpoch          TimerEpoch
	TransitionID        TransitionID
	Candidate           PrepareRequest
	Fence               Fence
	LastWake            AttemptResult
	LastSuccessfulWake  AttemptResult
	WakeIntentPersisted bool
	Suspended           bool
}

// LifecycleInput is one explicit timestamped input to the pure transition function.
//
// Only fields used by Event are read.
type LifecycleInput struct {
	Event          Event
	At             time.Time
	TransitionID   TransitionID
	RuntimeEpoch   RuntimeEpoch
	Host           AdmissionSnapshot
	Guest          ActivitySnapshot
	Timeout        time.Duration
	ConfigRevision ConfigRevision
	TimerEpoch     TimerEpoch
	Continuity     ContinuityEvent
	Fence          Fence
	Succeeded      bool
	Reason         Reason
	Attempt        AttemptResult
}

// LifecycleResult is one pure transition result and its required external effect.
type LifecycleResult struct {
	State   LifecycleState
	Effect  Effect
	Prepare PrepareRequest
	Fence   Fence
}
