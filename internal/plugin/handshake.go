// Package plugin holds the minimal out-of-process adapter handshake shared by
// the core (which launches + dials adapters) and every adapter (which announces
// itself). This is a deliberately small stand-in for the HashiCorp go-plugin
// handshake: enough to prove the out-of-process seam, swappable later.
//
// Protocol: after binding its listener, an adapter prints ONE line to stdout:
//
//	ISEP-ADAPTER-V1|<network>|<address>
//
// The core scans the adapter's stdout for that line, parses the address, and
// dials it as a gRPC client of isep.v1.Adapter.
package plugin

import "strings"

// Magic prefixes the handshake line so the core can distinguish it from any
// other stdout noise the adapter (or its libraries) might emit.
const Magic = "ISEP-ADAPTER-V1"

// HandshakeLine formats the line an adapter prints once it is listening.
func HandshakeLine(network, addr string) string {
	return strings.Join([]string{Magic, network, addr}, "|")
}

// ParseHandshake extracts the network and address from a stdout line. ok is
// false if the line is not a handshake line.
func ParseHandshake(line string) (network, addr string, ok bool) {
	parts := strings.Split(strings.TrimSpace(line), "|")
	if len(parts) != 3 || parts[0] != Magic {
		return "", "", false
	}
	return parts[1], parts[2], true
}
