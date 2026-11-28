package guestapi

const (
	// ProtocolVersion changes when peers cannot safely understand each other's frames.
	ProtocolVersion uint16 = 1

	// MaxFrameSize bounds every length-prefixed JSON frame.
	MaxFrameSize = 1 << 20

	GuestMAC        = "5a:94:ef:e4:0c:ee"
	GatewayMAC      = "5a:94:ef:e4:0c:01"
	GuestIPv4Prefix = "10.200.0.2/24"
	GuestIPv6Prefix = "fd00:5b58::2/64"
	GatewayIPv4     = "10.200.0.1"
	GatewayIPv6     = "fd00:5b58::1"
	NetworkMTU      = 1500

	AgentPort        uint32 = 1024
	HostPort         uint32 = 1025
	DockerPort       uint32 = 2375
	AgentSocketName         = "agent.sock"
	HostSocketName          = "host.sock"
	DockerSocketName        = "docker.sock"

	RegistryMirrorsKernelArgument = "sbxr.registry_mirrors"
)
