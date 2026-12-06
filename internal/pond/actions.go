package pond

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/Allergic2Bulletz/wani/internal/protocol"
)

// This file holds the pond's actions as plain methods on *Pond — list,
// upload, download, delete, inbox accept/decline, members — with no
// network code in them at all. internal/pond/host.go's network handlers
// are thin wrappers around these for a remote member talking over QUIC;
// internal/gui's "host self" endpoints call the exact same methods
// directly for the hosting device acting as a member of its own pond,
// without the self-dial-over-NAT problem that would come with making the
// host reach itself over the wire like a remote member would.

// FilesList returns the files in space that memberID is allowed to see.
func (p *Pond) FilesList(memberID, space string) ([]protocol.PondFileInfo, error) {
	member, err := p.Store.GetMember(memberID)
	if err != nil || member == nil {
		return nil, fmt.Errorf("unknown member")
	}
	if space == "" {
		space = SpaceShared
	}
	if !canRead(p.Settings, space, *member) {
		return nil, fmt.Errorf("not permitted")
	}

	files, err := p.Store.ListFiles(space)
	if err != nil {
		return nil, fmt.Errorf("internal error")
	}
	infos := make([]protocol.PondFileInfo, 0, len(files))
	for _, f := range files {
		uploaderName := f.UploaderID
		if uploader, err := p.Store.GetMember(f.UploaderID); err == nil && uploader != nil {
			uploaderName = uploader.DisplayName
		}
		infos = append(infos, protocol.PondFileInfo{
			ID:           f.FileID,
			Name:         f.Name,
			Size:         f.Size,
			UploaderName: uploaderName,
			CreatedAt:    f.CreatedAt.Unix(),
		})
	}
	return infos, nil
}

// MembersList returns every member of the pond.
func (p *Pond) MembersList() ([]protocol.PondMemberInfo, error) {
	members, err := p.Store.ListMembers()
	if err != nil {
		return nil, fmt.Errorf("internal error")
	}
	infos := make([]protocol.PondMemberInfo, 0, len(members))
	for _, m := range members {
		infos = append(infos, protocol.PondMemberInfo{
			MemberID:      m.MemberID,
			DisplayName:   m.DisplayName,
			IsAdmin:       m.IsAdmin,
			AcceptsDirect: m.AcceptsDirect,
		})
	}
	return infos, nil
}

// Delete removes a file memberID is allowed to delete (shared-folder
// uploader or admin — see canDelete).
func (p *Pond) Delete(memberID, fileID string) error {
	member, err := p.Store.GetMember(memberID)
	if err != nil || member == nil {
		return fmt.Errorf("unknown member")
	}
	f, err := p.Store.GetFile(fileID)
	if err != nil {
		return fmt.Errorf("internal error")
	}
	if f == nil {
		return fmt.Errorf("file not found")
	}
	if !canDelete(p.Settings, *member, *f) {
		return fmt.Errorf("not permitted")
	}
	return p.deleteStoredFile(*f)
}

// InboxAck marks an inbox item delivered after a successful download —
// the caller must already own the item (it's in their own inbox space).
func (p *Pond) InboxAck(memberID, fileID string) error {
	f, err := p.inboxFileForMember(memberID, fileID)
	if err != nil {
		return err
	}
	return p.deleteStoredFile(*f)
}

// InboxDecline deletes an inbox item without it ever being downloaded.
func (p *Pond) InboxDecline(memberID, fileID string) error {
	f, err := p.inboxFileForMember(memberID, fileID)
	if err != nil {
		return err
	}
	return p.deleteStoredFile(*f)
}

func (p *Pond) inboxFileForMember(memberID, fileID string) (*File, error) {
	f, err := p.Store.GetFile(fileID)
	if err != nil {
		return nil, fmt.Errorf("internal error")
	}
	if f == nil {
		return nil, fmt.Errorf("file not found")
	}
	if f.Space != InboxSpace(memberID) {
		return nil, fmt.Errorf("not permitted")
	}
	return f, nil
}

func (p *Pond) deleteStoredFile(f File) error {
	if err := os.Remove(filepath.Join(p.BlobsDir(), f.FileID)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return p.Store.DeleteFile(f.FileID)
}

// CheckUpload validates permissions, the file name, and the storage cap for
// an upload of size bytes by memberID — before any bytes move, per the
// MVP plan. target is "" or protocol.UploadTargetShared for the shared
// folder, or protocol.UploadTargetMember (with toMemberID) for the mail
// room. Returns the resolved storage space and sanitized file name.
func (p *Pond) CheckUpload(memberID, target, toMemberID, name string, size int64) (space, cleanName string, err error) {
	member, err := p.Store.GetMember(memberID)
	if err != nil || member == nil {
		return "", "", fmt.Errorf("unknown member")
	}
	if target == "" {
		target = protocol.UploadTargetShared
	}

	switch target {
	case protocol.UploadTargetShared:
		if !canWrite(p.Settings, SpaceShared, *member) {
			return "", "", fmt.Errorf("shared folder is disabled")
		}
		space = SpaceShared
	case protocol.UploadTargetMember:
		recipient, err := p.Store.GetMember(toMemberID)
		if err != nil || recipient == nil {
			return "", "", fmt.Errorf("unknown recipient")
		}
		if ok, reason := canSendToMember(p.Settings, *recipient); !ok {
			return "", "", fmt.Errorf("%s", reason)
		}
		space = InboxSpace(toMemberID)
	default:
		return "", "", fmt.Errorf("invalid upload target")
	}

	cleanName, err = sanitizeFileName(name)
	if err != nil {
		return "", "", fmt.Errorf("invalid file name")
	}
	if size < 0 {
		return "", "", fmt.Errorf("invalid size")
	}
	used, err := p.Store.TotalStorageUsed()
	if err != nil {
		return "", "", fmt.Errorf("internal error")
	}
	if used+size > p.Settings.StorageCapBytes {
		return "", "", fmt.Errorf("storage cap exceeded")
	}
	return space, cleanName, nil
}

// StoreUploadedBlob reads exactly size bytes from src (hash-verified),
// stores it under a new random file ID, and records its metadata. Callers
// must have already run CheckUpload. Returns the new file ID.
func (p *Pond) StoreUploadedBlob(space, name string, size int64, hash uint64, uploaderID string, src io.Reader) (fileID string, err error) {
	fileID, err = newFileID()
	if err != nil {
		return "", fmt.Errorf("file id: %w", err)
	}
	if err := receiveBlob(p.BlobsDir(), fileID, size, hash, src); err != nil {
		return "", fmt.Errorf("receive blob: %w", err)
	}

	now := time.Now()
	if err := p.Store.AddFile(File{
		FileID:     fileID,
		Space:      space,
		Name:       name,
		Size:       size,
		XXHash:     hash,
		UploaderID: uploaderID,
		CreatedAt:  now,
		ExpiresAt:  now,
		State:      "stored",
	}); err != nil {
		return "", fmt.Errorf("record file: %w", err)
	}
	return fileID, nil
}

// ResolveDownload looks up fileID and confirms memberID is allowed to read
// it, returning the file record on success.
func (p *Pond) ResolveDownload(memberID, fileID string) (*File, error) {
	member, err := p.Store.GetMember(memberID)
	if err != nil || member == nil {
		return nil, fmt.Errorf("unknown member")
	}
	f, err := p.Store.GetFile(fileID)
	if err != nil {
		return nil, fmt.Errorf("internal error")
	}
	if f == nil {
		return nil, fmt.Errorf("file not found")
	}
	if !canRead(p.Settings, f.Space, *member) {
		return nil, fmt.Errorf("not permitted")
	}
	return f, nil
}

// OpenBlob opens fileID's stored blob for reading.
func (p *Pond) OpenBlob(fileID string) (*os.File, error) {
	return os.Open(filepath.Join(p.BlobsDir(), fileID))
}
