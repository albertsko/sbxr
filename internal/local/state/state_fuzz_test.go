package state

import "testing"

func FuzzParseVM(f *testing.F) {
	f.Add([]byte(`{"generation":1,"desired_running":false,"processes":[]}`))
	f.Add([]byte(`{"generation":1,"intent":"wake","transition_id":7,"desired_running":true}`))
	f.Add(
		[]byte(
			`{"generation":1,"intent":"idle_stop","transition_id":8,"guest_boot_id":"boot",` +
				`"processes":[{"kind":"vm","pid":1,"start_time":2,"executable":"/bin/sbxr",` +
				`"generation":1,"boot_session":"host-boot"}]}`,
		),
	)
	f.Add(
		[]byte(
			`{"generation":1,"desired_running":true,"guest_boot_id":"boot",` +
				`"processes":[{"kind":"vm","pid":1,"start_time":2,"executable":"/bin/sbxr",` +
				`"generation":1,"boot_session":"host-boot"}]}`,
		),
	)
	f.Add([]byte("{"))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, data []byte) {
		vm, err := parseVM(data)
		if err != nil {
			return
		}

		if err := validateVM(vm); err != nil {
			t.Fatalf("parseVM returned invalid state: %v", err)
		}
	})
}
