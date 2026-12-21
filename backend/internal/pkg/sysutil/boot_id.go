package sysutil

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"time"
)

// BootIDHeader is returned on /health so clients and the admin UI can tell when
// a new worker process has taken over without waiting for /health to fail.
const BootIDHeader = "X-Sub2API-Boot-ID"

var bootID = initBootID()

func initBootID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("%x-%x", os.Getpid(), time.Now().UnixNano())
}

// BootID returns a per-process identifier unique to the current worker instance.
func BootID() string {
	return bootID
}
