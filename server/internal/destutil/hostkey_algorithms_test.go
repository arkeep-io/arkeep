package destutil

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/arkeep-io/arkeep/server/internal/db"
)

// hostSigners returns an ed25519, an ECDSA P-256 and an RSA host key, like an
// OpenSSH server has by default.
func hostSigners(t *testing.T) (ed, ec, rs ssh.Signer) {
	t.Helper()
	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519: %v", err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa: %v", err)
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa: %v", err)
	}
	var signers []ssh.Signer
	for _, k := range []any{edKey, ecKey, rsaKey} {
		s, err := ssh.NewSignerFromKey(k)
		if err != nil {
			t.Fatalf("signer: %v", err)
		}
		signers = append(signers, s)
	}
	return signers[0], signers[1], signers[2]
}

// skHostKey returns a security key (sk-ssh-ed25519) public key: a type the
// SSH client never offers as a host key algorithm.
func skHostKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519: %v", err)
	}
	blob := ssh.Marshal(struct {
		Name        string
		KeyBytes    []byte
		Application string
	}{ssh.KeyAlgoSKED25519, pub, "ssh:"})
	key, err := ssh.ParsePublicKey(blob)
	if err != nil {
		t.Fatalf("parse sk key: %v", err)
	}
	return key
}

func TestHostKeyAlgorithms(t *testing.T) {
	ed, ec, rs := hostSigners(t)
	sk := skHostKey(t)
	tests := []struct {
		name string
		keys []ssh.PublicKey
		want string
	}{
		{"ed25519", []ssh.PublicKey{ed.PublicKey()}, "ssh-ed25519"},
		{"ecdsa", []ssh.PublicKey{ec.PublicKey()}, "ecdsa-sha2-nistp256"},
		{"rsa signs with SHA-2 or SHA-1", []ssh.PublicKey{rs.PublicKey()}, "rsa-sha2-512 rsa-sha2-256 ssh-rsa"},
		{"several, in the order pinned, once each", []ssh.PublicKey{ed.PublicKey(), rs.PublicKey(), ed.PublicKey()}, "ssh-ed25519 rsa-sha2-512 rsa-sha2-256 ssh-rsa"},
		{"security key adds nothing", []ssh.PublicKey{sk, ec.PublicKey()}, "ecdsa-sha2-nistp256"},
		{"only a security key: no restriction", []ssh.PublicKey{sk}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := HostKeyAlgorithms(tt.keys); got != tt.want {
				t.Errorf("HostKeyAlgorithms = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestBuildEnvSFTPHostKeyAlgorithms: a pinned host key restricts the host key
// algorithms rclone offers to its own; no host key, no restriction.
func TestBuildEnvSFTPHostKeyAlgorithms(t *testing.T) {
	ed, _, _ := hostSigners(t)
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(ed.PublicKey())))
	const name = "RCLONE_CONFIG_ARKEEPSFTP_HOST_KEY_ALGORITHMS"

	env := BuildEnv(&db.Destination{Type: "sftp", Config: `{"host":"h","user":"u","path":"/p","host_key":"h ` + line + `"}`})
	if got := env[name]; got != "ssh-ed25519" {
		t.Errorf("%s = %q, want ssh-ed25519", name, got)
	}
	env = BuildEnv(&db.Destination{Type: "sftp", Config: `{"host":"h","user":"u","path":"/p"}`})
	if _, ok := env[name]; ok {
		t.Errorf("%s set without a host key", name)
	}
}

// TestPinnedKeyHandshake reproduces the failure with the SSH library rclone
// uses: against a server with ed25519, ECDSA and RSA host keys, a known_hosts
// file that pins only the ed25519 key fails with "knownhosts: key mismatch"
// when the client offers every algorithm (the server presents its ECDSA key),
// and connects when it offers HostKeyAlgorithms of the pinned key.
func TestPinnedKeyHandshake(t *testing.T) {
	ed, ec, rs := hostSigners(t)
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	for _, s := range []ssh.Signer{ed, ec, rs} {
		cfg.AddHostKey(s)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				if sc, chans, reqs, err := ssh.NewServerConn(c, cfg); err == nil {
					go ssh.DiscardRequests(reqs)
					go func() {
						for ch := range chans {
							_ = ch.Reject(ssh.Prohibited, "test server")
						}
					}()
					_ = sc.Wait()
				}
			}()
		}
	}()

	host, port, _ := net.SplitHostPort(ln.Addr().String())
	pinned := []ssh.PublicKey{ed.PublicKey()}
	file := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(file, []byte(knownHostsContent(host, port, pinned)), 0o600); err != nil {
		t.Fatalf("write known_hosts: %v", err)
	}
	callback, err := knownhosts.New(file)
	if err != nil {
		t.Fatalf("knownhosts: %v", err)
	}
	dial := func(algos []string) error {
		c, err := ssh.Dial("tcp", ln.Addr().String(), &ssh.ClientConfig{
			User: "u", HostKeyCallback: callback, HostKeyAlgorithms: algos,
		})
		if err == nil {
			_ = c.Close()
		}
		return err
	}

	if err := dial(nil); err == nil || !strings.Contains(err.Error(), "key mismatch") {
		t.Errorf("every algorithm offered: err = %v, want knownhosts: key mismatch", err)
	}
	if err := dial(strings.Fields(HostKeyAlgorithms(pinned))); err != nil {
		t.Errorf("pinned key's algorithms offered: %v, want a connection", err)
	}
}
