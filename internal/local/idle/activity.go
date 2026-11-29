package idle

var sortedKinds = [...]Kind{
	KindAttach,
	KindBuildKitSessions,
	KindBuilds,
	KindContainers,
	KindDNSQueries,
	KindDockerConnections,
	KindEgressTCP,
	KindEgressUDP,
	KindExec,
	KindGuestDockerConnections,
	KindHostRPC,
	KindHostShell,
	KindPublishedTCP,
	KindPublishedUDP,
}

// Count returns the count for kind and reports whether kind is valid.
func (counts ActivityCounts) Count(kind Kind) (uint32, bool) {
	count := activityCountPointer(&counts, kind)
	if count == nil {
		return 0, false
	}

	return *count, true
}

// Empty reports whether every activity count is zero.
func (counts ActivityCounts) Empty() bool {
	return counts.Total() == 0
}

// Total returns the sum of the overlapping activity counts.
//
// Total is useful only as a zero check or diagnostic. It is not a count of
// unique users.
func (counts ActivityCounts) Total() uint64 {
	return uint64(counts.DockerConnections) +
		uint64(counts.GuestDockerConnections) +
		uint64(counts.Containers) +
		uint64(counts.Builds) +
		uint64(counts.BuildKitSessions) +
		uint64(counts.Exec) +
		uint64(counts.Attach) +
		uint64(counts.PublishedTCP) +
		uint64(counts.PublishedUDP) +
		uint64(counts.EgressTCP) +
		uint64(counts.EgressUDP) +
		uint64(counts.DNSQueries) +
		uint64(counts.HostShell) +
		uint64(counts.HostRPC)
}

// Nonzero returns activity in stable lexical kind order.
func (counts ActivityCounts) Nonzero() []Activity {
	activity := make([]Activity, 0, len(sortedKinds))

	for _, kind := range sortedKinds {
		count, _ := counts.Count(kind)
		if count == 0 {
			continue
		}

		activity = append(activity, Activity{
			Kind:  kind,
			Count: count,
		})
	}

	return activity
}

func activityCountPointer(counts *ActivityCounts, kind Kind) *uint32 {
	switch kind {
	case KindDockerConnections:
		return &counts.DockerConnections
	case KindGuestDockerConnections:
		return &counts.GuestDockerConnections
	case KindContainers:
		return &counts.Containers
	case KindBuilds:
		return &counts.Builds
	case KindBuildKitSessions:
		return &counts.BuildKitSessions
	case KindExec:
		return &counts.Exec
	case KindAttach:
		return &counts.Attach
	case KindPublishedTCP:
		return &counts.PublishedTCP
	case KindPublishedUDP:
		return &counts.PublishedUDP
	case KindEgressTCP:
		return &counts.EgressTCP
	case KindEgressUDP:
		return &counts.EgressUDP
	case KindDNSQueries:
		return &counts.DNSQueries
	case KindHostShell:
		return &counts.HostShell
	case KindHostRPC:
		return &counts.HostRPC
	}

	return nil
}
