package api

// Method is a daemon JSON-RPC method name.
type Method string

const (
	MethodDaemonStatus    Method = "Daemon.Status"
	MethodDaemonStop      Method = "Daemon.Stop"
	MethodHostCreate      Method = "Host.Create"
	MethodHostList        Method = "Host.List"
	MethodHostStatus      Method = "Host.Status"
	MethodHostStart       Method = "Host.Start"
	MethodHostStop        Method = "Host.Stop"
	MethodHostRemove      Method = "Host.Remove"
	MethodHostUse         Method = "Host.Use"
	MethodHostShell       Method = "Host.Shell"
	MethodHostShellResize Method = "Host.ShellResize"
	MethodConfigWrite     Method = "Config.Write"
	MethodConfigStatus    Method = "Config.Status"
	MethodEgressList      Method = "Egress.List"
	MethodEgressAllow     Method = "Egress.Allow"
	MethodEgressDeny      Method = "Egress.Deny"
	MethodEgressRemove    Method = "Egress.Remove"
	MethodEgressDenied    Method = "Egress.Denied"
	MethodEgressAllowLast Method = "Egress.AllowLast"
	MethodCredAdd         Method = "Cred.Add"
	MethodCredList        Method = "Cred.List"
	MethodCredRemove      Method = "Cred.Remove"
	MethodCredTest        Method = "Cred.Test"
	MethodCARotate        Method = "CA.Rotate"
	MethodCAExport        Method = "CA.Export"
	MethodDoctorContainer Method = "Doctor.Container"
)

// String returns the wire name of m.
func (m Method) String() string {
	return string(m)
}
