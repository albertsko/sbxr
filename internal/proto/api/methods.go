package api

// Method is a daemon JSON-RPC method name.
type Method string

const (
	MethodDaemonStatus Method = "Daemon.Status"
	MethodDaemonStop   Method = "Daemon.Stop"
	MethodHostCreate   Method = "Host.Create"
	MethodHostList     Method = "Host.List"
	MethodHostStatus   Method = "Host.Status"
	MethodHostStart    Method = "Host.Start"
	MethodHostStop     Method = "Host.Stop"
	MethodHostRemove   Method = "Host.Remove"
	MethodHostUse      Method = "Host.Use"
	MethodHostShell    Method = "Host.Shell"
	MethodConfigWrite  Method = "Config.Write"
	MethodConfigStatus Method = "Config.Status"
)

// String returns the wire name of m.
func (m Method) String() string {
	return string(m)
}
