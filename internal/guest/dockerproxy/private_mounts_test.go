package dockerproxy

import "testing"

func TestPrivateBindSources(t *testing.T) {
	t.Parallel()

	for _, body := range []string{
		`{"HostConfig":{"Binds":["/run/sbxr/dockerd.sock:/engine"]}}`,
		`{"HostConfig":{"Mounts":[{"Type":"bind","Source":"/var/run/sbxr","Target":"/state"}]}}`,
		`{"HostConfig":{"Binds":["/:/guest:ro"]}}`,
	} {
		if err := rejectPrivateBindSources([]byte(body)); err == nil {
			t.Errorf("accepted private mount: %s", body)
		}
	}

	for _, body := range []string{
		`{"HostConfig":{"Binds":["public:/state"]}}`,
		`{"HostConfig":{"Mounts":[{"Type":"bind","Source":"/run/sbxr-example","Target":"/work"}]}}`,
	} {
		if err := rejectPrivateBindSources([]byte(body)); err != nil {
			t.Errorf("ordinary mount rejected: %v", err)
		}
	}
}
