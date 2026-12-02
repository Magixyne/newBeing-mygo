package store

import (
	"crypto/rand"
	"encoding/hex"
)

func newID() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
