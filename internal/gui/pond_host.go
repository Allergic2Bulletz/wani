package gui

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/cespare/xxhash/v2"

	"github.com/Allergic2Bulletz/wani/internal/appdata"
	"github.com/Allergic2Bulletz/wani/internal/client"
	"github.com/Allergic2Bulletz/wani/internal/identity"
	"github.com/Allergic2Bulletz/wani/internal/pond"
	"github.com/Allergic2Bulletz/wani/internal/protocol"
)

type hostStatusResponse struct {
	Hosting       bool                      `json:"hosting"`
	PondID        string                    `json:"pond_id,omitempty"`
	PondName      string                    `json:"pond_name,omitempty"`
	Online        bool                      `json:"online,omitempty"`
	OwnerMemberID string                    `json:"owner_member_id,omitempty"`
	InboxCount    int                       `json:"inbox_count"`
	Members       []protocol.PondMemberInfo `json:"members,omitempty"`
	StorageUsed   int64                     `json:"storage_used"`
	Settings      protocol.PondSettings     `json:"settings,omitempty"`
}

// handleHostStatus reports whether this device is hosting a pond and, if
// so, its current state — read directly from the in-process Pond/Store,
// not over the wire (the host doesn't need to dial itself).
func (s *Server) handleHostStatus(w http.ResponseWriter, r *http.Request) {
	s.hostMu.Lock()
	p := s.hostPond
	online := s.hostUp
	s.hostMu.Unlock()

	if p == nil {
		json.NewEncoder(w).Encode(hostStatusResponse{Hosting: false}) //nolint:errcheck
		return
	}

	members, err := p.MembersList()
	if err != nil {
		http.Error(w, "list members: "+err.Error(), http.StatusInternalServerError)
		return
	}
	used, err := p.Store.TotalStorageUsed()
	if err != nil {
		http.Error(w, "storage used: "+err.Error(), http.StatusInternalServerError)
		return
	}
	owner, err := identity.LoadOrCreateDeviceKey(appdata.DeviceKeyPath(s.opts.DataDir))
	if err != nil {
		http.Error(w, "device key: "+err.Error(), http.StatusInternalServerError)
		return
	}
	inboxCount, err := p.Store.CountFiles(pond.InboxSpace(owner.Fingerprint()))
	if err != nil {
		http.Error(w, "inbox count: "+err.Error(), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(hostStatusResponse{ //nolint:errcheck
		Hosting: true, PondID: p.ID(), PondName: p.Name, Online: online,
		OwnerMemberID: owner.Fingerprint(), InboxCount: inboxCount,
		Members: members, StorageUsed: used, Settings: p.Settings,
	})
}

type hostCreateRequest struct {
	Name string `json:"name"`
}

// handleHostCreate creates and starts serving a new pond on this device,
// with the documented MVP defaults — the settings form only appears after
// creation (see handleHostSettings), matching the CLI's `pond create`.
func (s *Server) handleHostCreate(w http.ResponseWriter, r *http.Request) {
	var req hostCreateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
		http.Error(w, "missing name", http.StatusBadRequest)
		return
	}

	s.hostMu.Lock()
	alreadyHosting := s.hostPond != nil
	s.hostMu.Unlock()
	if alreadyHosting {
		http.Error(w, "this device is already hosting a pond", http.StatusConflict)
		return
	}

	owner, err := identity.LoadOrCreateDeviceKey(appdata.DeviceKeyPath(s.opts.DataDir))
	if err != nil {
		http.Error(w, "device key: "+err.Error(), http.StatusInternalServerError)
		return
	}
	p, err := pond.Create(s.opts.DataDir, req.Name, pond.DefaultSettings(), owner)
	if err != nil {
		http.Error(w, "create pond: "+err.Error(), http.StatusInternalServerError)
		return
	}
	s.startHosting(p)
	w.WriteHeader(http.StatusCreated)
}

// handleHostInvite creates a one-time invite code, same flow as the CLI's
// `pond invite`.
func (s *Server) handleHostInvite(w http.ResponseWriter, r *http.Request) {
	s.hostMu.Lock()
	p := s.hostPond
	s.hostMu.Unlock()
	if p == nil {
		http.Error(w, "not hosting a pond", http.StatusConflict)
		return
	}
	owner, err := identity.LoadOrCreateDeviceKey(appdata.DeviceKeyPath(s.opts.DataDir))
	if err != nil {
		http.Error(w, "device key: "+err.Error(), http.StatusInternalServerError)
		return
	}

	reqCtx, reqCancel := s.requestCtx(r)
	defer reqCancel()
	ctx, cancel := context.WithTimeout(reqCtx, 30*time.Second)
	defer cancel()
	sc, err := client.Connect(ctx, s.opts.ServerURL)
	if err != nil {
		http.Error(w, "connect: "+err.Error(), http.StatusInternalServerError)
		return
	}
	defer sc.Close()

	nameplate, err := sc.PondInviteCreate(p.ID())
	if err != nil {
		http.Error(w, "invite: "+err.Error(), http.StatusInternalServerError)
		return
	}
	words, err := protocol.GenerateCode(4)
	if err != nil {
		http.Error(w, "invite: "+err.Error(), http.StatusInternalServerError)
		return
	}
	fullCode := nameplate + "-" + words
	if err := p.Store.CreateInvite(nameplate, fullCode, owner.Fingerprint(), 24*time.Hour); err != nil {
		http.Error(w, "invite: "+err.Error(), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"code": fullCode}) //nolint:errcheck
}

// handleHostSettings saves updated settings and applies them to the
// running Host immediately — unlike the CLI's `pond serve`, no restart is
// needed, since this server holds the exact same *pond.Pond the Host reads
// its settings from on every request.
func (s *Server) handleHostSettings(w http.ResponseWriter, r *http.Request) {
	var settings protocol.PondSettings
	if err := json.NewDecoder(r.Body).Decode(&settings); err != nil {
		http.Error(w, "invalid settings", http.StatusBadRequest)
		return
	}
	s.hostMu.Lock()
	defer s.hostMu.Unlock()
	if s.hostPond == nil {
		http.Error(w, "not hosting a pond", http.StatusConflict)
		return
	}
	if err := s.hostPond.Store.SaveSettings(s.hostPond.Name, settings); err != nil {
		http.Error(w, "save settings: "+err.Error(), http.StatusInternalServerError)
		return
	}
	s.hostPond.Settings = settings
	w.WriteHeader(http.StatusOK)
}

// hostSelf returns the hosted pond and the hosting device's own member ID
// — the owner's device key is the same identity as the "Owner" member row
// pond.Create added, so this device can act as a normal member of its own
// pond without ever dialing itself over the network (which would mean NAT
// hole-punching to its own public address — unreliable at best).
func (s *Server) hostSelf() (*pond.Pond, string, error) {
	s.hostMu.Lock()
	p := s.hostPond
	s.hostMu.Unlock()
	if p == nil {
		return nil, "", fmt.Errorf("not hosting a pond")
	}
	owner, err := identity.LoadOrCreateDeviceKey(appdata.DeviceKeyPath(s.opts.DataDir))
	if err != nil {
		return nil, "", fmt.Errorf("device key: %w", err)
	}
	return p, owner.Fingerprint(), nil
}

func (s *Server) handleHostSelfFiles(w http.ResponseWriter, r *http.Request) {
	p, ownerID, err := s.hostSelf()
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	space := pond.SpaceShared
	if r.URL.Query().Get("space") == "inbox" {
		space = pond.InboxSpace(ownerID)
	}
	files, err := p.FilesList(ownerID, space)
	if err != nil {
		http.Error(w, "files: "+err.Error(), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(files) //nolint:errcheck
}

func (s *Server) handleHostSelfMembers(w http.ResponseWriter, r *http.Request) {
	p, _, err := s.hostSelf()
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	members, err := p.MembersList()
	if err != nil {
		http.Error(w, "members: "+err.Error(), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(members) //nolint:errcheck
}

// hostSelfUpload is shared by handleHostSelfUpload (shared folder) and
// handleHostSelfSend (a member's inbox) — the only difference is target.
func (s *Server) hostSelfUpload(w http.ResponseWriter, r *http.Request, target string) {
	var req struct {
		Path       string `json:"path"`
		ToMemberID string `json:"to_member_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Path == "" {
		http.Error(w, "missing path", http.StatusBadRequest)
		return
	}
	p, ownerID, err := s.hostSelf()
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}

	f, err := os.Open(req.Path)
	if err != nil {
		http.Error(w, "open file: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		http.Error(w, "stat file: "+err.Error(), http.StatusInternalServerError)
		return
	}

	h := xxhash.New()
	if _, err := io.Copy(h, f); err != nil {
		http.Error(w, "hash file: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		http.Error(w, "seek file: "+err.Error(), http.StatusInternalServerError)
		return
	}

	space, name, err := p.CheckUpload(ownerID, target, req.ToMemberID, filepath.Base(req.Path), info.Size())
	if err != nil {
		http.Error(w, "upload: "+err.Error(), http.StatusBadRequest)
		return
	}
	fileID, err := p.StoreUploadedBlob(space, name, info.Size(), h.Sum64(), ownerID, f)
	if err != nil {
		http.Error(w, "upload: "+err.Error(), http.StatusInternalServerError)
		return
	}

	if target == protocol.UploadTargetMember {
		s.hostMu.Lock()
		host := s.host
		s.hostMu.Unlock()
		if host != nil {
			host.NotifyMember(req.ToMemberID, protocol.PondEvent{
				Type: protocol.PondEventInbox,
				File: &protocol.PondFileInfo{
					ID: fileID, Name: name, Size: info.Size(),
					UploaderName: "Owner", CreatedAt: time.Now().Unix(),
				},
			})
		}
	}

	json.NewEncoder(w).Encode(map[string]string{"file_id": fileID}) //nolint:errcheck
}

func (s *Server) handleHostSelfUpload(w http.ResponseWriter, r *http.Request) {
	s.hostSelfUpload(w, r, protocol.UploadTargetShared)
}

func (s *Server) handleHostSelfSend(w http.ResponseWriter, r *http.Request) {
	s.hostSelfUpload(w, r, protocol.UploadTargetMember)
}

func (s *Server) handleHostSelfDownload(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FileID string `json:"file_id"`
		OutDir string `json:"out_dir"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.FileID == "" {
		http.Error(w, "missing file id", http.StatusBadRequest)
		return
	}
	p, ownerID, err := s.hostSelf()
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	outDir, err := resolveOutDir(req.OutDir)
	if err != nil {
		http.Error(w, "downloads dir: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := s.downloadBlobTo(p, ownerID, req.FileID, outDir); err != nil {
		http.Error(w, "download: "+err.Error(), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"out_dir": outDir}) //nolint:errcheck
}

func (s *Server) handleHostSelfDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FileID string `json:"file_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.FileID == "" {
		http.Error(w, "missing file id", http.StatusBadRequest)
		return
	}
	p, ownerID, err := s.hostSelf()
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err := p.Delete(ownerID, req.FileID); err != nil {
		http.Error(w, "delete: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleHostSelfInboxAccept(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FileID string `json:"file_id"`
		OutDir string `json:"out_dir"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.FileID == "" {
		http.Error(w, "missing file id", http.StatusBadRequest)
		return
	}
	p, ownerID, err := s.hostSelf()
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	outDir, err := resolveOutDir(req.OutDir)
	if err != nil {
		http.Error(w, "downloads dir: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := s.downloadBlobTo(p, ownerID, req.FileID, outDir); err != nil {
		http.Error(w, "download: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := p.InboxAck(ownerID, req.FileID); err != nil {
		http.Error(w, "downloaded, but failed to acknowledge: "+err.Error(), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"out_dir": outDir}) //nolint:errcheck
}

func (s *Server) handleHostSelfInboxDecline(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FileID string `json:"file_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.FileID == "" {
		http.Error(w, "missing file id", http.StatusBadRequest)
		return
	}
	p, ownerID, err := s.hostSelf()
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err := p.InboxDecline(ownerID, req.FileID); err != nil {
		http.Error(w, "decline: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// downloadBlobTo resolves and copies fileID's blob to outDir, verifying the
// hash — the local-file equivalent of client.PondDownload.
func (s *Server) downloadBlobTo(p *pond.Pond, memberID, fileID, outDir string) error {
	f, err := p.ResolveDownload(memberID, fileID)
	if err != nil {
		return err
	}
	name, err := sanitizePondFileName(f.Name)
	if err != nil {
		return fmt.Errorf("pond sent an invalid file name")
	}
	src, err := p.OpenBlob(f.FileID)
	if err != nil {
		return fmt.Errorf("open blob: %w", err)
	}
	defer src.Close()

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	dst, err := os.Create(filepath.Join(outDir, name))
	if err != nil {
		return err
	}
	defer dst.Close()

	h := xxhash.New()
	if _, err := io.Copy(io.MultiWriter(dst, h), src); err != nil {
		return err
	}
	if h.Sum64() != f.XXHash {
		return fmt.Errorf("xxHash mismatch — stored file may be corrupt")
	}
	return nil
}

func sanitizePondFileName(name string) (string, error) {
	base := filepath.Base(filepath.FromSlash(name))
	if base == "" || base == "." || base == ".." || base == string(filepath.Separator) {
		return "", fmt.Errorf("invalid file name")
	}
	return base, nil
}
