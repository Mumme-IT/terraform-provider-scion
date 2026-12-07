package gitssh

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const maxSSHInput = 64 << 10

var publicKeyType = regexp.MustCompile(`^(ssh|ecdsa|sk)-[0-9a-z@.-]+$`)

// publicFingerprint checks the public wire prefix and keeps arbitrary text or
// comments out of responses. The Hub is responsible for admitting the keys.
func publicFingerprint(keyType, encoded string) string {
	if !publicKeyType.MatchString(keyType) {
		return ""
	}
	wire, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(wire) <= 4+len(keyType) || binary.BigEndian.Uint32(wire[:4]) != uint32(len(keyType)) ||
		string(wire[4:4+len(keyType)]) != keyType || base64.StdEncoding.EncodeToString(wire) != encoded {
		return ""
	}
	sum := sha256.Sum256(wire)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

func matchesPublicKey(publicKey, keyType, fingerprint string) bool {
	encoded, ok := strings.CutPrefix(publicKey, keyType+" ")
	calculated := publicFingerprint(keyType, encoded)
	return ok && calculated != "" && calculated == fingerprint
}

func normalizeKnownHosts(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if len(raw) > maxSSHInput || strings.ContainsRune(raw, '\x00') {
		return "", errors.New("Known Hosts input exceeds the limit or contains invalid characters")
	}
	var canonical []string
	var firstHost string
	seen := map[string]bool{}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 || publicFingerprint(fields[1], fields[2]) == "" {
			return "", errors.New("supply valid public Known Hosts lines without markers")
		}
		host, ok := normalizeHostToken(fields[0])
		if !ok || (firstHost != "" && host != firstHost) {
			return "", errors.New("all Known Hosts lines must name the same explicit host and port")
		}
		firstHost = host
		normalized := host + " " + fields[1] + " " + fields[2]
		if !seen[normalized] {
			canonical = append(canonical, normalized)
			seen[normalized] = true
		}
	}
	if len(canonical) == 0 {
		return "", errors.New("supply a public Known Hosts line or an explicit empty string to clear the pins")
	}
	return strings.Join(canonical, "\n"), nil
}

func normalizeHostToken(token string) (string, bool) {
	if strings.HasPrefix(token, "[") {
		host, portText, err := net.SplitHostPort(token)
		port, portErr := strconv.Atoi(portText)
		if err != nil || portErr != nil || !explicitHost(host) || port < 1 || port > 65535 {
			return "", false
		}
		return knownHostToken(host, port), true
	}
	if !explicitHost(token) {
		return "", false
	}
	return knownHostToken(token, 22), true
}

func explicitHost(host string) bool {
	return host != "" && !strings.ContainsAny(host, "*?!|,[]/\\") &&
		strings.IndexFunc(host, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) < 0 &&
		(!strings.ContainsRune(host, ':') || net.ParseIP(host) != nil)
}

func knownHostToken(host string, port int) string {
	host = strings.ToLower(host)
	if port == 22 {
		return host
	}
	return fmt.Sprintf("[%s]:%d", host, port)
}
