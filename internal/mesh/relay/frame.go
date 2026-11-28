// Package relay forwards WireGuard packets between devices that cannot reach
// each other directly. Packets stay encrypted from one device to the other:
// the relay sees only who they are for.
//
// A device opens one TLS connection to the relay and both sides then exchange
// frames:
//
//	2 bytes   payload length, big endian (0 is a keepalive)
//	32 bytes  the other device's public key
//	payload   one WireGuard packet
//
// Towards the relay the key names the destination. From the relay it names the
// sender, and the relay fills it in itself, so it cannot be forged.
package relay

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"time"
)

// Upgrade is the protocol name used to switch an HTTPS request to frames.
const Upgrade = "mtnet-relay"

const (
	maxPayload = 4096 // far above any packet on a 1280-byte tunnel
	headerSize = 2 + len(Key{})
	queueSize  = 256

	keepaliveEvery = 25 * time.Second
	readTimeout    = 3 * keepaliveEvery
	writeTimeout   = 15 * time.Second
)

// Key is a device's WireGuard public key.
type Key [32]byte

// Packet is one WireGuard packet and the device at the other end.
type Packet struct {
	Peer Key
	Data []byte
}

var errTooLong = errors.New("relay frame is too long")

func writeFrame(w *bufio.Writer, p Packet) error {
	if len(p.Data) > maxPayload {
		return errTooLong
	}
	var header [headerSize]byte
	binary.BigEndian.PutUint16(header[:], uint16(len(p.Data)))
	copy(header[2:], p.Peer[:])
	if _, err := w.Write(header[:]); err != nil {
		return err
	}
	_, err := w.Write(p.Data)
	return err
}

func readFrame(r *bufio.Reader) (Packet, error) {
	var header [headerSize]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return Packet{}, err
	}
	n := int(binary.BigEndian.Uint16(header[:]))
	if n > maxPayload {
		return Packet{}, errTooLong
	}
	p := Packet{Peer: Key(header[2:]), Data: make([]byte, n)}
	_, err := io.ReadFull(r, p.Data)
	return p, err
}
