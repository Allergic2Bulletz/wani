package identity

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"time"

	"crypto/tls"
)

// DeviceKey is a long-lived Ed25519 identity for this device (or a pond).
// Unlike EphemeralIdentity, it's persisted to disk and reused across runs —
// the key *is* the identity; there are no accounts.
type DeviceKey struct {
	Private ed25519.PrivateKey
	Public  ed25519.PublicKey
}

// LoadOrCreateDeviceKey reads an Ed25519 private key (PEM-encoded) from path,
// or generates one and saves it (mode 0600) if the file doesn't exist yet.
func LoadOrCreateDeviceKey(path string) (*DeviceKey, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		block, _ := pem.Decode(data)
		if block == nil {
			return nil, fmt.Errorf("identity.LoadOrCreateDeviceKey: %s: not a valid PEM file", path)
		}
		key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("identity.LoadOrCreateDeviceKey: parse key: %w", err)
		}
		priv, ok := key.(ed25519.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("identity.LoadOrCreateDeviceKey: %s: not an Ed25519 key", path)
		}
		return &DeviceKey{Private: priv, Public: priv.Public().(ed25519.PublicKey)}, nil
	}
	if !os.IsNotExist(err) {
		return nil, fmt.Errorf("identity.LoadOrCreateDeviceKey: read %s: %w", path, err)
	}

	key, err := GenerateDeviceKey()
	if err != nil {
		return nil, fmt.Errorf("identity.LoadOrCreateDeviceKey: %w", err)
	}
	if err := key.Save(path); err != nil {
		return nil, fmt.Errorf("identity.LoadOrCreateDeviceKey: %w", err)
	}
	return key, nil
}

// GenerateDeviceKey creates a fresh Ed25519 keypair without persisting it —
// useful when the eventual save path depends on the key itself, e.g. a
// pond's directory is named after its own fingerprint.
func GenerateDeviceKey() (*DeviceKey, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("identity.GenerateDeviceKey: %w", err)
	}
	return &DeviceKey{Private: priv, Public: pub}, nil
}

// Save writes the key to path as PEM (mode 0600), creating parent
// directories as needed.
func (k *DeviceKey) Save(path string) error {
	der, err := x509.MarshalPKCS8PrivateKey(k.Private)
	if err != nil {
		return fmt.Errorf("identity.DeviceKey.Save: marshal: %w", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("identity.DeviceKey.Save: mkdir: %w", err)
	}
	if err := os.WriteFile(path, pemBytes, 0o600); err != nil {
		return fmt.Errorf("identity.DeviceKey.Save: write %s: %w", path, err)
	}
	return nil
}

// Fingerprint returns the hex-encoded SHA-256 digest of the public key.
// This is the device's member ID (or a pond's pond ID, when it's the pond's
// own key) — trust-on-first-use, like an SSH host key fingerprint.
func (k *DeviceKey) Fingerprint() string {
	sum := sha256.Sum256(k.Public)
	return hex.EncodeToString(sum[:])
}

// TLSCertificate returns a self-signed certificate wrapping this key, for use
// in mutual TLS. Validity is intentionally long (10 years) — the cert itself
// proves nothing on its own; identity is established by pinning the public
// key (via Fingerprint), the same trust-on-first-use model as the key itself.
func (k *DeviceKey) TLSCertificate() (tls.Certificate, error) {
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: k.Fingerprint()},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(10 * 365 * 24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, k.Public, k.Private)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("identity.TLSCertificate: %w", err)
	}
	return tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  k.Private,
	}, nil
}

// FingerprintFromPublicKey returns the same fingerprint Fingerprint would
// compute, for a raw public key received from a peer (e.g. over TLS or in a
// join request), so both sides agree on the same identity string.
func FingerprintFromPublicKey(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:])
}
