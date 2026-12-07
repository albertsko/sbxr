//nolint:paralleltest // daemonTestStore isolates process environment.
package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

func TestAutostartCommand(t *testing.T) {
	store := daemonTestStore(t)
	createTestVM(t, store)

	for _, value := range []string{"on", autostartOff, "on"} {
		if err := run([]string{"vm", autostartCommandName, daemonTestVM, value}, io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}

		saved, err := store.Read(daemonTestVM)
		if err != nil || saved.Autostart != (value == "on") {
			t.Fatalf("after %s: autostart=%t err=%v", value, saved.Autostart, err)
		}
	}

	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{daemonTestVM, "true"}, "want on or off"},
		{[]string{daemonTestVM, "ON"}, "want on or off"},
		{[]string{credentialMissingVM, autostartOff}, "no such file"},
		{[]string{"../escape", autostartOff}, "VM name"},
	} {
		err := run(append([]string{"vm", autostartCommandName}, test.args...), io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%v: error = %v, want %q", test.args, err, test.want)
		}
	}

	lock, err := store.Lock(daemonTestVM)
	if err != nil {
		t.Fatal(err)
	}

	err = run([]string{"vm", autostartCommandName, daemonTestVM, autostartOff}, io.Discard, io.Discard)

	lock.Close()

	if err == nil || !strings.Contains(err.Error(), "stop it first") {
		t.Fatalf("busy: %v", err)
	}

	saved, err := store.Read(daemonTestVM)
	if err != nil || !saved.Autostart {
		t.Fatalf("invalid or busy request changed autostart: %t %v", saved.Autostart, err)
	}

	if _, err := os.Stat(store.Run); !os.IsNotExist(err) {
		t.Fatalf("autostart touched the runtime directory: %v", err)
	}
}
