package guest

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto"
)

func TestBootToken(t *testing.T) {
	t.Parallel()

	token, err := bootToken("console=hvc0 sbxr.token=a=b quiet\n")
	if err != nil || token != "a=b" {
		t.Fatalf("bootToken = %q, %v", token, err)
	}

	if _, err := bootToken("other.sbxr.token=x sbxr.token="); err == nil {
		t.Fatal("accepted missing token")
	}
}

func TestExecRoundTrip(t *testing.T) {
	t.Parallel()

	owner, conn := net.Pipe()
	defer owner.Close()

	if err := owner.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	hello := proto.Hello{Token: "boot", Disk: true}

	go func() {
		req, err := handshake(conn, hello)
		if err != nil {
			t.Error(err)
			conn.Close()

			return
		}

		var s supervisor
		s.serve(conn, req, log.New(io.Discard, "", 0))
	}()

	dec := json.NewDecoder(owner)

	var got proto.Hello
	if err := dec.Decode(&got); err != nil || got != hello {
		t.Fatalf("hello = %+v, %v", got, err)
	}

	req := proto.Request{
		Op:    proto.OpExec,
		Args:  []string{"/bin/sh", "-c", `cat; printf '%s' "$1" >&2; exit 42`, "sh", "a b $HOME *"},
		Stdin: []byte{0xff, 0, '\n'},
	}
	if err := json.NewEncoder(owner).Encode(req); err != nil {
		t.Fatal(err)
	}

	var res proto.Response
	if err := dec.Decode(&res); err != nil {
		t.Fatal(err)
	}

	if res.Error != "" || res.ExitCode != 42 || !bytes.Equal(res.Stdout, req.Stdin) || string(res.Stderr) != req.Args[4] {
		t.Fatalf("unexpected response: %+v", res)
	}
}

func TestExecFailures(t *testing.T) {
	t.Parallel()

	var s supervisor
	for _, args := range [][]string{nil, {"/no-such-command"}} {
		res := s.execute(t.Context(), proto.Request{Op: proto.OpExec, Args: args})
		if res.ExitCode != 1 || res.Error == "" {
			t.Fatalf("exec %q: %+v", args, res)
		}
	}

	res := s.execute(t.Context(), proto.Request{Op: proto.OpExec, Args: []string{"/bin/sh", "-c", "kill -TERM $$"}})
	if res.ExitCode != 143 || res.Error != "" {
		t.Fatalf("signal exit: %+v", res)
	}
}
