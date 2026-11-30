package flows

import (
	"net/netip"
	"testing"
)

const credentialAdmissionName = "api.example.com"

func TestCredentialFlowReason(t *testing.T) {
	t.Parallel()

	destination := netip.MustParseAddrPort("192.0.2.10:443")

	tests := []struct {
		name           string
		classification classification
		destination    netip.AddrPort
		want           string
	}{
		{
			name: "admitted",
			classification: classification{
				names:  []string{credentialAdmissionName},
				name:   credentialAdmissionName,
				source: nameSourceSNI,
			},
			destination: destination,
			want:        "",
		},
		{
			name: "plaintext",
			classification: classification{
				names:  []string{credentialAdmissionName},
				name:   credentialAdmissionName,
				source: nameSourceHost,
				http:   true,
			},
			destination: destination,
			want:        ReasonCredentialHTTPS,
		},
		{
			name: "dns fallback",
			classification: classification{
				names:  []string{credentialAdmissionName},
				name:   credentialAdmissionName,
				source: nameSourceDNS,
			},
			destination: destination,
			want:        ReasonCredentialTLS,
		},
		{
			name: "wrong port",
			classification: classification{
				names:  []string{credentialAdmissionName},
				name:   credentialAdmissionName,
				source: nameSourceSNI,
			},
			destination: netip.MustParseAddrPort("192.0.2.10:8443"),
			want:        ReasonCredentialTLS,
		},
		{
			name: "ech",
			classification: classification{
				names:  []string{credentialAdmissionName},
				name:   credentialAdmissionName,
				source: nameSourceSNI,
				ech:    true,
			},
			destination: destination,
			want:        ReasonCredentialECH,
		},
		{
			name: "unbound",
			classification: classification{
				name:   credentialAdmissionName,
				source: nameSourceSNI,
			},
			destination: destination,
			want:        ReasonCredentialUnbound,
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got := credentialFlowReason(testCase.classification, testCase.destination)
			if got != testCase.want {
				t.Fatalf("credentialFlowReason() = %q, want %q", got, testCase.want)
			}
		})
	}
}
