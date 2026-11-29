package api

import (
	"encoding/json/v2"
	"reflect"
	"testing"
	"time"
)

func TestEgressMethodNames(t *testing.T) {
	t.Parallel()

	methods := map[Method]string{
		MethodEgressList:      "Egress.List",
		MethodEgressAllow:     "Egress.Allow",
		MethodEgressDeny:      "Egress.Deny",
		MethodEgressRemove:    "Egress.Remove",
		MethodEgressDenied:    "Egress.Denied",
		MethodEgressAllowLast: "Egress.AllowLast",
	}

	for method, want := range methods {
		if got := method.String(); got != want {
			t.Errorf("%s.String() = %q, want %q", method, got, want)
		}
	}
}

func TestEgressDeniedResultJSONRoundTrip(t *testing.T) {
	t.Parallel()

	want := EgressDeniedResult{
		Events: []EgressAuditEvent{{
			ID:         42,
			Time:       time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC),
			Host:       "dev",
			Kind:       "flow",
			Proto:      "tcp",
			Dst:        "203.0.113.10:443",
			Name:       "example.com",
			NameSource: "sni",
			Verdict:    "deny",
			Reason:     "default_deny",
			Rule:       "",
			Generation: 7,
			Count:      2,
			Gap:        false,
			Error:      "",
		}},
		Cursor: 42,
	}

	payload, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}

	var got EgressDeniedResult
	if err := json.Unmarshal(payload, &got, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("round trip = %#v, want %#v", got, want)
	}
}

func TestEgressAuditEventCannotRepresentRequestSecrets(t *testing.T) {
	t.Parallel()

	eventType := reflect.TypeFor[EgressAuditEvent]()
	for _, forbidden := range []string{"Header", "Headers", "URL", "Body", "RequestLine", "Secret"} {
		if _, ok := eventType.FieldByName(forbidden); ok {
			t.Errorf("EgressAuditEvent unexpectedly exposes %s", forbidden)
		}
	}
}
