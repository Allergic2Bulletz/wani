package pond

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/cespare/xxhash/v2"
)

// sanitizeFileName returns just the base name of name, rejecting anything
// that isn't a plain file name. Files are stored on disk under a random ID
// (see newFileID), never the uploaded name, so this is about rejecting
// nonsense input rather than path traversal — there's no path to traverse.
func sanitizeFileName(name string) (string, error) {
	base := filepath.Base(filepath.FromSlash(name))
	if base == "" || base == "." || base == ".." || base == string(filepath.Separator) {
		return "", fmt.Errorf("invalid file name")
	}
	return base, nil
}

// newFileID returns a random hex ID for a newly stored file.
func newFileID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("pond.newFileID: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// receiveBlob reads exactly size bytes from src into a new temp file under
// blobsDir, verifying the xxHash as it goes. On success it renames the temp
// file to fileID; on any mismatch the temp file is removed and an error is
// returned — no partial or corrupt blob is ever left in place under a real
// file ID.
func receiveBlob(blobsDir, fileID string, size int64, wantHash uint64, src io.Reader) error {
	tmp, err := os.CreateTemp(blobsDir, ".upload-*")
	if err != nil {
		return fmt.Errorf("pond.receiveBlob: create temp: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) //nolint:errcheck // no-op once successfully renamed away

	h := xxhash.New()
	dst := io.MultiWriter(tmp, h)
	n, copyErr := io.CopyN(dst, src, size)
	if closeErr := tmp.Close(); closeErr != nil && copyErr == nil {
		return fmt.Errorf("pond.receiveBlob: close temp: %w", closeErr)
	}
	if copyErr != nil {
		return fmt.Errorf("pond.receiveBlob: copy: %w", copyErr)
	}
	if n != size {
		return fmt.Errorf("pond.receiveBlob: short read: got %d bytes, want %d", n, size)
	}
	if h.Sum64() != wantHash {
		return fmt.Errorf("pond.receiveBlob: xxHash mismatch")
	}

	if err := os.Rename(tmpPath, filepath.Join(blobsDir, fileID)); err != nil {
		return fmt.Errorf("pond.receiveBlob: rename: %w", err)
	}
	return nil
}
