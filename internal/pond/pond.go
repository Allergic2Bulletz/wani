package pond

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Allergic2Bulletz/wani/internal/identity"
)

// Pond is a hosted pond: its own identity, its database, and where its
// member-uploaded files live on disk (blobs/, unused until M3).
type Pond struct {
	Key      *identity.DeviceKey
	Dir      string // dataDir/ponds/<pondID>
	Store    *Store
	Name     string
	Settings Settings
}

// ID returns the pond's ID — the fingerprint of its own key, same concept
// as a member ID.
func (p *Pond) ID() string {
	return p.Key.Fingerprint()
}

// BlobsDir returns where uploaded files are stored (reserved for M3).
func (p *Pond) BlobsDir() string {
	return filepath.Join(p.Dir, "blobs")
}

func pondsDir(dataDir string) string {
	return filepath.Join(dataDir, "ponds")
}

// Create generates a new pond keypair, its database, and inserts owner (the
// current device) as the first, admin member.
func Create(dataDir, name string, settings Settings, owner *identity.DeviceKey) (*Pond, error) {
	key, err := identity.GenerateDeviceKey()
	if err != nil {
		return nil, fmt.Errorf("pond.Create: generate pond key: %w", err)
	}

	pondID := key.Fingerprint()
	dir := filepath.Join(pondsDir(dataDir), pondID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("pond.Create: mkdir: %w", err)
	}
	if err := key.Save(filepath.Join(dir, "pond_key")); err != nil {
		return nil, fmt.Errorf("pond.Create: save pond key: %w", err)
	}

	if err := os.MkdirAll(filepath.Join(dir, "blobs"), 0o700); err != nil {
		return nil, fmt.Errorf("pond.Create: mkdir blobs: %w", err)
	}

	store, err := OpenStore(filepath.Join(dir, "pond.db"))
	if err != nil {
		return nil, fmt.Errorf("pond.Create: %w", err)
	}
	if err := store.SaveSettings(name, settings); err != nil {
		store.Close() //nolint:errcheck
		return nil, fmt.Errorf("pond.Create: %w", err)
	}
	now := time.Now()
	if err := store.AddMember(Member{
		MemberID:      owner.Fingerprint(),
		PubKey:        owner.Public,
		DisplayName:   "Owner",
		IsAdmin:       true,
		AcceptsDirect: true,
		JoinedAt:      now,
		LastSeen:      now,
	}); err != nil {
		store.Close() //nolint:errcheck
		return nil, fmt.Errorf("pond.Create: add owner: %w", err)
	}

	return &Pond{Key: key, Dir: dir, Store: store, Name: name, Settings: settings}, nil
}

// Open loads the one pond hosted in dataDir (the MVP supports hosting a
// single pond per device — see docs/mvp/MVP_PLAN.md's auto-start note).
// Returns an error if none exists or more than one does.
func Open(dataDir string) (*Pond, error) {
	entries, err := os.ReadDir(pondsDir(dataDir))
	if err != nil {
		return nil, fmt.Errorf("pond.Open: no hosted pond found: %w", err)
	}
	var pondID string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(pondsDir(dataDir), e.Name(), "pond_key")); err == nil {
			if pondID != "" {
				return nil, fmt.Errorf("pond.Open: multiple hosted ponds found under %s; the MVP supports only one", pondsDir(dataDir))
			}
			pondID = e.Name()
		}
	}
	if pondID == "" {
		return nil, fmt.Errorf("pond.Open: no hosted pond found under %s — run 'pond create' first", pondsDir(dataDir))
	}
	return OpenByID(dataDir, pondID)
}

// OpenByID loads a specific hosted pond by its ID.
func OpenByID(dataDir, pondID string) (*Pond, error) {
	dir := filepath.Join(pondsDir(dataDir), pondID)
	key, err := identity.LoadOrCreateDeviceKey(filepath.Join(dir, "pond_key"))
	if err != nil {
		return nil, fmt.Errorf("pond.OpenByID: %w", err)
	}
	store, err := OpenStore(filepath.Join(dir, "pond.db"))
	if err != nil {
		return nil, fmt.Errorf("pond.OpenByID: %w", err)
	}
	name, settings, err := store.LoadSettings()
	if err != nil {
		store.Close() //nolint:errcheck
		return nil, fmt.Errorf("pond.OpenByID: %w", err)
	}
	return &Pond{Key: key, Dir: dir, Store: store, Name: name, Settings: settings}, nil
}
