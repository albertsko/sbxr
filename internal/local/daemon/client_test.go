package daemon

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/albertsko/sbxr/internal/vm"
)

func TestDaemonClientBounds(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name, body string
		start      bool
		want       string
	}{
		{"large-list", `[]` + strings.Repeat(" ", 1<<20), false, "1 MiB"},
		{"trailing-list", `[] []`, false, "decode"},
		{"invalid-list", `{`, false, "decode"},
		{"missing-start-status", `{}`, true, testRunning},
		{"stopped-start", `{"status":{"state":"stopped"}}`, true, testRunning},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			run := shortDirectory(t)
			serveUnix(
				t,
				filepath.Join(run, "daemon.sock"),
				http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-Sbxr-Version", testVersion)
					_, _ = fmt.Fprint(w, test.body)
				}),
			)
			client := Client{Run: run}

			var err error
			if test.start {
				_, err = client.Start(t.Context(), testVM, nil)
			} else {
				_, _, err = client.List(t.Context())
			}

			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("response accepted/wrong error: %v", err)
			}
		})
	}
}

func TestDaemonClientStartRequests(t *testing.T) {
	t.Parallel()
	run := shortDirectory(t)

	var calls atomic.Int32

	serveUnix(t, filepath.Join(run, "daemon.sock"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)

		request, err := DecodeStart(r.Body)
		if err != nil {
			t.Error(err)
		}

		if r.URL.Path == "/v1/vms/reuse/start" && request.Ports != nil {
			t.Error("reuse sent explicit ports")
		}

		if r.URL.Path == "/v1/vms/override/start" &&
			(request.Ports == nil || len(*request.Ports) != 1 || (*request.Ports)[0].HostPort != 8080) {
			t.Error("override lost", request)
		}

		w.Header().Set("X-Sbxr-Version", testVersion)
		_, _ = fmt.Fprint(w, `{"status":{"state":"running","workload":"none"},"error":""}`)
	}))
	client := Client{Run: run}

	for _, name := range []string{"reuse", "override"} {
		var ports *[]vm.Port
		if name == "override" {
			ports = &[]vm.Port{{HostPort: 8080, GuestPort: 80}}
		}

		status, err := client.Start(t.Context(), name, ports)
		if err != nil || status.State != testRunning {
			t.Fatalf("start = %+v %v", status, err)
		}
	}

	if _, err := client.Start(t.Context(), "../bad", nil); err == nil {
		t.Error("invalid name accepted")
	}

	ports := make([]vm.Port, 10000)
	if _, err := client.Start(t.Context(), "oversize", &ports); err == nil {
		t.Error("oversize request accepted")
	}

	if err := client.Detach(t.Context(), ""); err == nil {
		t.Error("empty expected version accepted")
	}

	if calls.Load() != 2 {
		t.Fatalf("invalid requests reached daemon: %d calls", calls.Load())
	}
}

func TestDaemonWireContract(t *testing.T) {
	t.Parallel()
	t.Run("strict-start", func(t *testing.T) {
		t.Parallel()

		for _, wire := range []string{`{}`, `{"ports":null}`, `{"ports":[]}`} {
			request, err := DecodeStart(strings.NewReader(wire))
			if err != nil {
				t.Fatal(err)
			}

			if wire == `{"ports":[]}` {
				if request.Ports == nil || len(*request.Ports) != 0 {
					t.Fatalf("clear lost: %+v", request)
				}
			} else if request.Ports != nil {
				t.Fatalf("reuse lost: %+v", request)
			}
		}

		for _, wire := range []string{
			`{"ports":[],"unknown":true}`, `{} {}`, `{"ports":{}}`, "", testNull, `{}` + strings.Repeat(" ", 64<<10),
		} {
			if _, err := DecodeStart(strings.NewReader(wire)); err == nil {
				t.Errorf("accepted malformed/oversize input: %.80s", wire)
			}
		}
	})
	t.Run("client", func(t *testing.T) {
		t.Parallel()
		run := shortDirectory(t)
		serveUnix(t, filepath.Join(run, "daemon.sock"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Sbxr-Version", testVersion)

			switch r.URL.Path {
			case "/v1/vms":
				if r.Method != http.MethodGet {
					t.Error("list method", r.Method)
				}

				_, _ = fmt.Fprint(w, `[{"name":"alpha","state":"running","ports":[]}]`)
			case "/v1/vms/alpha/start":
				if r.Method != http.MethodPost {
					t.Error("start method", r.Method)
				}

				request, err := DecodeStart(r.Body)
				if err != nil || request.Ports == nil || len(*request.Ports) != 0 {
					t.Errorf("clear wire: %+v %v", request, err)
				}

				_, _ = fmt.Fprint(w, `{"status":{"state":"running","workload":"failed"},"error":"missing executable"}`)
			case "/v1/detach":
				if r.Header.Get("If-Match") != `"`+testVersion+`"` || r.Method != http.MethodPost {
					t.Errorf("detach wire: %s %v", r.Method, r.Header)
				}

				w.WriteHeader(http.StatusAccepted)
			default:
				t.Error("unexpected request", r.URL.Path)
				http.NotFound(w, r)
			}
		}))
		client := Client{Run: run}

		entries, version, err := client.List(t.Context())
		if err != nil || version != testVersion || len(entries) != 1 || entries[0].Name != testVM {
			t.Fatalf("list = %+v %q %v", entries, version, err)
		}

		status, err := client.Start(t.Context(), testVM, &[]vm.Port{})
		if status.State != testRunning || err == nil || !strings.Contains(err.Error(), "missing executable") {
			t.Fatalf("failed workload = %+v %v", status, err)
		}

		if err := client.Detach(t.Context(), testVersion); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("response-errors", func(t *testing.T) {
		t.Parallel()

		for _, code := range []int{200, 400, 404, 409, 500, 503, 307} {
			t.Run(fmt.Sprint(code), func(t *testing.T) {
				t.Parallel()
				run := shortDirectory(t)
				serveUnix(
					t,
					filepath.Join(run, "daemon.sock"),
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Location", "http://must-not-follow.invalid/")

						if code != 200 {
							w.Header().Set("X-Sbxr-Version", testVersion)
						}

						w.WriteHeader(code)
						_, _ = fmt.Fprint(w, `{"error":"`+strings.Repeat("x", 2<<20)+`"}`)
					}),
				)

				_, version, err := (Client{Run: run}).List(t.Context())
				if err == nil || len(err.Error()) > 8192 {
					t.Fatalf("unbounded/missing error: %.100s", err)
				}

				if code == 200 && !strings.Contains(err.Error(), "version") {
					t.Fatalf("missing version not diagnosed: %v", err)
				}

				if code != 200 && version != testVersion {
					t.Fatalf("error version = %q", version)
				}
			})
		}
	})
}

func TestDaemonListRequiresArray(t *testing.T) {
	t.Parallel()

	for _, body := range []string{testNull, "[]"} {
		t.Run(body, func(t *testing.T) {
			t.Parallel()
			run := shortDirectory(t)
			serveUnix(
				t,
				filepath.Join(run, "daemon.sock"),
				http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-Sbxr-Version", testVersion)
					_, _ = fmt.Fprint(w, body)
				}),
			)

			entries, version, err := (Client{Run: run}).List(t.Context())
			if version != testVersion {
				t.Fatalf("version = %q", version)
			}

			if body == testNull {
				if err == nil || !strings.Contains(err.Error(), "array") {
					t.Fatalf("null list: %v", err)
				}
			} else if err != nil || entries == nil || len(entries) != 0 {
				t.Fatalf("empty array: %+v %v", entries, err)
			}
		})
	}
}

func TestDaemonErrorRequiresVersion(t *testing.T) {
	t.Parallel()
	run := shortDirectory(t)
	serveUnix(t, filepath.Join(run, "daemon.sock"), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = fmt.Fprint(w, `{"error":"unavailable"}`)
	}))

	_, version, err := (Client{Run: run}).List(t.Context())
	if err == nil || !strings.Contains(err.Error(), "missing version header") || version != "" {
		t.Fatalf("missing error version: %q %v", version, err)
	}
}

func TestDaemonClientDefiniteStartFailure(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"absent", "rejected", "workload"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			run := shortDirectory(t)
			if mode != "absent" {
				serveUnix(
					t,
					filepath.Join(run, "daemon.sock"),
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("X-Sbxr-Version", testVersion)

						if mode == "rejected" {
							http.Error(w, "rejected", http.StatusServiceUnavailable)
							return
						}

						_, _ = fmt.Fprint(
							w,
							`{"status":{"state":"running","workload":"failed"},"error":"workload failed"}`,
						)
					}),
				)
			}

			_, err := (Client{Run: run}).Start(t.Context(), testVM, nil)
			if err == nil || errors.Is(err, ErrAmbiguous) {
				t.Fatalf("definite %s failure: %v", mode, err)
			}
		})
	}
}
