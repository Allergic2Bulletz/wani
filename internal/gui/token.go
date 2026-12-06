package gui

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
)

// newToken returns a random hex string used to authenticate browser API calls
// to this instance's localhost server (so no other page on the machine can
// call it without knowing the token shown in the URL).
func newToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("gui.newToken: %w", err)
	}
	return hex.EncodeToString(b), nil
}
