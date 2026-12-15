// Package id generates the sortable identifiers used across the gateway:
// prefix + "_" + Crockford base32 of (48-bit millisecond timestamp | 80 bits of
// randomness), e.g. cred_01J...
package id

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/binary"
	"time"
)

// Alphabet is Crockford base32 (I, L, O and U removed); ASCII ascending order
// keeps lexicographic order equal to time order.
const Alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

var enc = base32.NewEncoding(Alphabet).WithPadding(base32.NoPadding)

// New returns a new identifier with the given prefix.
func New(prefix string) string {
	var raw [16]byte
	ms := uint64(time.Now().UnixMilli())
	var ts [8]byte
	binary.BigEndian.PutUint64(ts[:], ms)
	copy(raw[0:6], ts[2:8])
	if _, err := rand.Read(raw[6:]); err != nil {
		panic("id: cannot read random bytes: " + err.Error())
	}
	return prefix + "_" + enc.EncodeToString(raw[:])
}
