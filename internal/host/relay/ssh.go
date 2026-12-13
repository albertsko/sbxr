package relay

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// CheckAgent verifies that SSH_AUTH_SOCK answers an identities request.
func CheckAgent(path string) error {
	conn, _, err := openAgent(context.Background(), path)
	if err != nil {
		return err
	}

	_ = conn.Close()

	return nil
}

func openAgent(ctx context.Context, path string) (net.Conn, *signingAgent, error) {
	info, err := os.Stat(path)
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		return nil, nil, errors.New("SSH_AUTH_SOCK must name a Unix socket")
	}

	var dialer net.Dialer

	dialer.Timeout = 5 * time.Second

	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, nil, fmt.Errorf("connect to SSH agent: %w", err)
	}

	a := &signingAgent{path: path, info: info, client: agent.NewClient(conn)}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	if _, err := a.List(); err != nil {
		_ = conn.Close()

		return nil, nil, fmt.Errorf("check SSH agent: %w", err)
	}

	_ = conn.SetDeadline(time.Time{})

	return conn, a, nil
}

// SSH serves authenticated guest connections for one boot. Keep the validated
// connection open and never redial, even if a replacement reuses the inode.
func SSH(ctx context.Context, listener net.Listener, token, path string) error {
	if token == "" {
		return errors.New("missing SSH relay boot token")
	}

	conn, a, err := openAgent(ctx, path)
	if err != nil {
		return err
	}

	context.AfterFunc(ctx, func() {
		_ = listener.Close()
		_ = conn.Close()
	})

	go func() {
		for {
			guest, err := listener.Accept()
			if err != nil {
				return
			}

			go serveSSH(ctx, guest, token, a)
		}
	}()

	return nil
}

func serveSSH(ctx context.Context, guest net.Conn, token string, a *signingAgent) {
	defer func() { _ = guest.Close() }()

	stop := context.AfterFunc(ctx, func() { _ = guest.Close() })
	defer stop()

	_ = guest.SetDeadline(time.Now().Add(5 * time.Second))

	got := make([]byte, len(token))
	if _, err := io.ReadFull(guest, got); err != nil || subtle.ConstantTimeCompare(got, []byte(token)) != 1 {
		return
	}

	_ = guest.SetDeadline(time.Time{})
	_ = agent.ServeAgent(a, guest)
}

type signingAgent struct {
	path   string
	info   os.FileInfo
	client agent.ExtendedAgent
}

func (a *signingAgent) check() error {
	info, err := os.Stat(a.path)
	if err != nil || !os.SameFile(a.info, info) {
		return errors.New("SSH agent socket disappeared or changed")
	}

	return nil
}

func (a *signingAgent) List() ([]*agent.Key, error) {
	if err := a.check(); err != nil {
		return nil, err
	}

	keys, err := a.client.List()
	if err != nil {
		return nil, fmt.Errorf("list SSH keys: %w", err)
	}

	return keys, nil
}

func (a *signingAgent) Sign(key ssh.PublicKey, data []byte) (*ssh.Signature, error) {
	return a.SignWithFlags(key, data, 0)
}

func (a *signingAgent) SignWithFlags(key ssh.PublicKey, data []byte, flags agent.SignatureFlags) (*ssh.Signature, error) {
	if err := a.check(); err != nil {
		return nil, err
	}

	sig, err := a.client.SignWithFlags(key, data, flags)
	if err != nil {
		return nil, fmt.Errorf("sign with SSH agent: %w", err)
	}

	return sig, nil
}

var errDenied = errors.New("SSH relay permits only listing and signing")

func (*signingAgent) Add(agent.AddedKey) error   { return errDenied }
func (*signingAgent) Remove(ssh.PublicKey) error { return errDenied }
func (*signingAgent) RemoveAll() error           { return errDenied }
func (*signingAgent) Lock([]byte) error          { return errDenied }
func (*signingAgent) Unlock([]byte) error        { return errDenied }
func (*signingAgent) Signers() ([]ssh.Signer, error) {
	return nil, errDenied
}

func (*signingAgent) Extension(string, []byte) ([]byte, error) {
	return nil, agent.ErrExtensionUnsupported
}
