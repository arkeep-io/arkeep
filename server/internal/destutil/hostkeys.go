package destutil

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// SFTPKnownHostsEnv carries the known_hosts content of an SFTP destination to
// the agent. It is not an rclone variable: the agent writes the content to a
// private file and points rclone's known_hosts_file option at it, so the server
// never chooses a path on the agent (SEC-31).
const SFTPKnownHostsEnv = "ARKEEP_SFTP_KNOWN_HOSTS"

// ParseHostKeys parses the host key field of an SFTP destination: one or more
// lines as printed by ssh-keyscan ("host type base64", hashed hosts included)
// or bare public keys ("type base64"). Blank lines and # comments are skipped.
// The host part of a line is ignored: the destination's own host and port are
// what the agent checks.
func ParseHostKeys(text string) ([]ssh.PublicKey, error) {
	var keys []ssh.PublicKey
	for i, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "@") {
			return nil, fmt.Errorf("line %d: @cert-authority and @revoked markers are not supported", i+1)
		}
		if _, _, key, _, _, err := ssh.ParseKnownHosts([]byte(line)); err == nil {
			keys = append(keys, key)
			continue
		}
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			return nil, fmt.Errorf("line %d is not an SSH host key", i+1)
		}
		keys = append(keys, key)
	}
	if len(keys) == 0 {
		return nil, errors.New("no host key found: paste the output of ssh-keyscan")
	}
	return keys, nil
}

// hostKeyAlgorithms maps a pinned host key's type to the host key algorithms
// that verify with it, in rclone's (golang.org/x/crypto/ssh) names. An RSA key
// signs with SHA-2 or, on old servers, SHA-1.
var hostKeyAlgorithms = map[string][]string{
	ssh.KeyAlgoED25519:  {ssh.KeyAlgoED25519},
	ssh.KeyAlgoECDSA256: {ssh.KeyAlgoECDSA256},
	ssh.KeyAlgoECDSA384: {ssh.KeyAlgoECDSA384},
	ssh.KeyAlgoECDSA521: {ssh.KeyAlgoECDSA521},
	ssh.KeyAlgoRSA:      {ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA},
}

// HostKeyAlgorithms returns the host key algorithms the SSH client must offer
// so the server proves itself with one of keys, space separated as rclone's
// host_key_algorithms option takes them, or "" when no key type is known.
//
// Without it the client offers every algorithm it supports, ECDSA first. A
// server that has an ECDSA key as well then presents that one, and a
// known_hosts file that pins only its ed25519 key (one line of ssh-keyscan,
// the common case) rejects the connection: "knownhosts: key mismatch".
// Security keys (sk-*) and certificates are not host key algorithms the client
// offers, so they add nothing; with only such keys nothing is restricted.
func HostKeyAlgorithms(keys []ssh.PublicKey) string {
	var algos []string
	for _, k := range keys {
		for _, a := range hostKeyAlgorithms[k.Type()] {
			if !slices.Contains(algos, a) {
				algos = append(algos, a)
			}
		}
	}
	return strings.Join(algos, " ")
}

// knownHostsContent builds a known_hosts file trusting keys for host:port.
func knownHostsContent(host, port string, keys []ssh.PublicKey) string {
	if port == "" {
		port = "22"
	}
	addr := []string{net.JoinHostPort(host, port)}
	var sb strings.Builder
	for _, k := range keys {
		sb.WriteString(knownhosts.Line(addr, k))
		sb.WriteString("\n")
	}
	return sb.String()
}
