package suite

const (
	Core      = "core"
	Egress    = "egress"
	Lifecycle = "lifecycle"
	Recovery  = "recovery"
	Helpers   = "helpers"
)

// Step names a workflow and its owning shard.
type Step struct {
	Name  string
	Shard string
}

// Shards returns the independently runnable VM suite shards.
func Shards() []string {
	return []string{Core, Egress, Lifecycle, Recovery}
}

// Registry returns the real E2E workflow order and assignments.
func Registry() []Step {
	return []Step{
		{Name: "initialize", Shard: ""},
		{Name: "shell_resize", Shard: Core},
		{Name: "golden_path", Shard: Core},
		{Name: "container_trust_rotation", Shard: Core},
		{Name: "credentials", Shard: Core},
		{Name: "egress_golden_path", Shard: Egress},
		{Name: "egress_bypass_security", Shard: Egress},
		{Name: "docker_workflows", Shard: Core},
		{Name: "port_policy", Shard: Egress},
		{Name: "stopped_host_wakes", Shard: Lifecycle},
		{Name: "dns_refresh", Shard: Egress},
		{Name: "resume", Shard: Lifecycle},
		{Name: "queued_resume", Shard: Lifecycle},
		{Name: "live_rpc", Shard: Lifecycle},
		{Name: "pull_idle", Shard: Lifecycle},
		{Name: "idle_activity", Shard: Lifecycle},
		{Name: "shared_wake", Shard: Recovery},
		{Name: "failed_wake", Shard: Recovery},
		{Name: "crash_after_idle", Shard: Recovery},
		{Name: "crash_boundaries", Shard: Recovery},
		{Name: "remove_leaves_nothing", Shard: ""},
	}
}
