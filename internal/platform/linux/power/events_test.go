package power

import (
	"slices"
	"testing"

	"github.com/godbus/dbus/v5"
)

func TestDecodePrepareSignal(t *testing.T) {
	t.Parallel()

	owner := ":1.42"
	tests := []struct {
		name    string
		signal  *dbus.Signal
		want    Event
		wantErr bool
	}{
		{
			name: "suspend",
			signal: &dbus.Signal{
				Sender: owner,
				Path:   managerPath,
				Name:   prepareSignal,
				Body:   []any{true},
			},
			want: EventSuspend,
		},
		{
			name: "resume",
			signal: &dbus.Signal{
				Sender: owner,
				Path:   managerPath,
				Name:   prepareSignal,
				Body:   []any{false},
			},
			want: EventResume,
		},
		{
			name: "wrong sender",
			signal: &dbus.Signal{
				Sender: ":1.99",
				Path:   managerPath,
				Name:   prepareSignal,
				Body:   []any{true},
			},
			wantErr: true,
		},
		{
			name: "wrong path",
			signal: &dbus.Signal{
				Sender: owner,
				Path:   dbusPath,
				Name:   prepareSignal,
				Body:   []any{true},
			},
			wantErr: true,
		},
		{
			name: "wrong body",
			signal: &dbus.Signal{
				Sender: owner,
				Path:   managerPath,
				Name:   prepareSignal,
				Body:   []any{"true"},
			},
			wantErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			decoded, err := decodeSignal(test.signal, owner)
			if (err != nil) != test.wantErr {
				t.Fatalf("decodeSignal() error = %v, wantErr %t", err, test.wantErr)
			}

			if decoded.event != test.want {
				t.Errorf("decodeSignal() event = %s, want %s", decoded.event, test.want)
			}
		})
	}
}

func TestDecodeOwnerSignalRequiresExactBusIdentity(t *testing.T) {
	t.Parallel()

	signal := &dbus.Signal{
		Sender: dbusService,
		Path:   dbusPath,
		Name:   ownerSignal,
		Body:   []any{loginService, ":1.1", ":1.2"},
	}

	decoded, err := decodeSignal(signal, ":1.1")
	if err != nil {
		t.Fatal(err)
	}

	if decoded.event != EventCoverageLost || !decoded.reconnect {
		t.Errorf("decodeSignal() = %+v, want coverage loss and reconnect", decoded)
	}
}

func TestEventValuesRemainStable(t *testing.T) {
	t.Parallel()

	got := EventValues()
	want := []Event{EventSuspend, EventResume, EventRefresh, EventCoverageLost}

	if !slices.Equal(got, want) {
		t.Errorf("EventValues() = %v, want %v", got, want)
	}
}

func FuzzDecodeSignal(f *testing.F) {
	f.Add(":1.42", string(managerPath), prepareSignal, byte(0), true)
	f.Add(dbusService, string(dbusPath), ownerSignal, byte(1), false)
	f.Add("", "", "", byte(3), false)

	f.Fuzz(func(
		t *testing.T,
		sender string,
		path string,
		name string,
		bodyKind byte,
		sleeping bool,
	) {
		var body []any

		switch bodyKind % 4 {
		case 0:
			body = []any{sleeping}
		case 1:
			body = []any{loginService, ":1.1", ":1.2"}
		case 2:
			body = []any{"not-a-boolean"}
		case 3:
		}

		signal := &dbus.Signal{
			Sender: sender,
			Path:   dbus.ObjectPath(path),
			Name:   name,
			Body:   body,
		}

		decoded, err := decodeSignal(signal, ":1.42")
		if err != nil {
			return
		}

		if !decoded.event.IsAEvent() {
			t.Fatalf("decodeSignal() returned invalid event %d", decoded.event)
		}
	})
}
