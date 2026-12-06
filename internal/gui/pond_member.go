package gui

import (
	"encoding/json"
	"net/http"

	"github.com/Allergic2Bulletz/wani/internal/client"
	"github.com/Allergic2Bulletz/wani/internal/protocol"
)

type pondListItem struct {
	PondID      string `json:"pond_id"`
	PondName    string `json:"pond_name"`
	MemberID    string `json:"member_id"`
	DisplayName string `json:"display_name"`
	Online      bool   `json:"online"`
	InboxCount  int    `json:"inbox_count"`
}

// handlePondsList lists every pond this device has joined, with the
// online/inbox status this server's background watch loops keep fresh.
func (s *Server) handlePondsList(w http.ResponseWriter, r *http.Request) {
	ponds, err := client.ListJoinedPonds(s.opts.DataDir)
	if err != nil {
		http.Error(w, "list ponds: "+err.Error(), http.StatusInternalServerError)
		return
	}
	items := make([]pondListItem, 0, len(ponds))
	for _, p := range ponds {
		st := s.pondStatusSnapshot(p.PondID)
		items = append(items, pondListItem{
			PondID: p.PondID, PondName: p.PondName, MemberID: p.MyMemberID, DisplayName: p.DisplayName,
			Online: st.Online, InboxCount: st.InboxCount,
		})
	}
	json.NewEncoder(w).Encode(items) //nolint:errcheck
}

type pondJoinRequest struct {
	Code        string `json:"code"`
	DisplayName string `json:"display_name"`
}

// handlePondJoin joins a pond via an invite code and starts watching it.
func (s *Server) handlePondJoin(w http.ResponseWriter, r *http.Request) {
	var req pondJoinRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Code == "" || req.DisplayName == "" {
		http.Error(w, "missing code or display name", http.StatusBadRequest)
		return
	}
	ctx, cancel := s.requestCtx(r)
	defer cancel()
	info, err := client.JoinPond(ctx, s.opts.ServerURL, req.Code, req.DisplayName, s.opts.DataDir)
	if err != nil {
		http.Error(w, "join: "+err.Error(), http.StatusInternalServerError)
		return
	}
	s.watchPond(info.PondID)
	json.NewEncoder(w).Encode(info) //nolint:errcheck
}

// handlePondHello forces a fresh connect — used for a manual refresh / "My
// profile" view — and updates this pond's cached status.
func (s *Server) handlePondHello(w http.ResponseWriter, r *http.Request) {
	pondID := r.PathValue("pondID")
	ctx, cancel := s.requestCtx(r)
	defer cancel()
	resp, err := client.ConnectPond(ctx, s.opts.ServerURL, pondID, s.opts.DataDir)
	if err != nil {
		s.setOnline(pondID, false)
		http.Error(w, "hello: "+err.Error(), http.StatusInternalServerError)
		return
	}
	s.statusMu.Lock()
	s.status[pondID] = &pondStatus{Online: true, InboxCount: resp.InboxCount}
	s.statusMu.Unlock()
	json.NewEncoder(w).Encode(resp) //nolint:errcheck
}

func (s *Server) handlePondMembers(w http.ResponseWriter, r *http.Request) {
	pondID := r.PathValue("pondID")
	ctx, cancel := s.requestCtx(r)
	defer cancel()
	members, err := client.PondMembersList(ctx, s.opts.ServerURL, pondID, s.opts.DataDir)
	if err != nil {
		http.Error(w, "members: "+err.Error(), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(members) //nolint:errcheck
}

// handlePondFiles lists either the shared folder (?space=shared, the
// default) or the caller's own inbox (?space=inbox).
func (s *Server) handlePondFiles(w http.ResponseWriter, r *http.Request) {
	pondID := r.PathValue("pondID")
	ctx, cancel := s.requestCtx(r)
	defer cancel()
	var files []protocol.PondFileInfo
	var err error
	if r.URL.Query().Get("space") == "inbox" {
		files, err = client.PondInboxList(ctx, s.opts.ServerURL, pondID, s.opts.DataDir)
	} else {
		files, err = client.PondFilesList(ctx, s.opts.ServerURL, pondID, s.opts.DataDir, "shared")
	}
	if err != nil {
		http.Error(w, "files: "+err.Error(), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(files) //nolint:errcheck
}

type pondUploadRequest struct {
	Path string `json:"path"`
}

// handlePondUpload uploads to the shared folder. It blocks until the
// transfer finishes — pond files are expected to be small enough in the
// MVP that a progress bar isn't needed, unlike Send/Receive which can wait
// indefinitely for a peer.
func (s *Server) handlePondUpload(w http.ResponseWriter, r *http.Request) {
	pondID := r.PathValue("pondID")
	var req pondUploadRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Path == "" {
		http.Error(w, "missing path", http.StatusBadRequest)
		return
	}
	ctx, cancel := s.requestCtx(r)
	defer cancel()
	fileID, err := client.PondUpload(ctx, s.opts.ServerURL, pondID, s.opts.DataDir, req.Path, nil)
	if err != nil {
		http.Error(w, "upload: "+err.Error(), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"file_id": fileID}) //nolint:errcheck
}

type pondSendRequest struct {
	ToMemberID string `json:"to_member_id"`
	Path       string `json:"path"`
}

func (s *Server) handlePondSend(w http.ResponseWriter, r *http.Request) {
	pondID := r.PathValue("pondID")
	var req pondSendRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Path == "" || req.ToMemberID == "" {
		http.Error(w, "missing recipient or path", http.StatusBadRequest)
		return
	}
	ctx, cancel := s.requestCtx(r)
	defer cancel()
	fileID, err := client.PondSendToMember(ctx, s.opts.ServerURL, pondID, s.opts.DataDir, req.ToMemberID, req.Path, nil)
	if err != nil {
		http.Error(w, "send: "+err.Error(), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"file_id": fileID}) //nolint:errcheck
}

type pondFileRequest struct {
	FileID string `json:"file_id"`
	OutDir string `json:"out_dir"`
}

func (s *Server) handlePondDownload(w http.ResponseWriter, r *http.Request) {
	pondID := r.PathValue("pondID")
	var req pondFileRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.FileID == "" {
		http.Error(w, "missing file id", http.StatusBadRequest)
		return
	}
	outDir, err := resolveOutDir(req.OutDir)
	if err != nil {
		http.Error(w, "downloads dir: "+err.Error(), http.StatusInternalServerError)
		return
	}
	ctx, cancel := s.requestCtx(r)
	defer cancel()
	if err := client.PondDownload(ctx, s.opts.ServerURL, pondID, s.opts.DataDir, req.FileID, outDir, nil); err != nil {
		http.Error(w, "download: "+err.Error(), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"out_dir": outDir}) //nolint:errcheck
}

func (s *Server) handlePondDelete(w http.ResponseWriter, r *http.Request) {
	pondID := r.PathValue("pondID")
	var req pondFileRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.FileID == "" {
		http.Error(w, "missing file id", http.StatusBadRequest)
		return
	}
	ctx, cancel := s.requestCtx(r)
	defer cancel()
	if err := client.PondDelete(ctx, s.opts.ServerURL, pondID, s.opts.DataDir, req.FileID); err != nil {
		http.Error(w, "delete: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// handlePondInboxAccept downloads an inbox item and then acknowledges it —
// the two-step flow `pond inbox-accept` performs as one CLI command.
func (s *Server) handlePondInboxAccept(w http.ResponseWriter, r *http.Request) {
	pondID := r.PathValue("pondID")
	var req pondFileRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.FileID == "" {
		http.Error(w, "missing file id", http.StatusBadRequest)
		return
	}
	outDir, err := resolveOutDir(req.OutDir)
	if err != nil {
		http.Error(w, "downloads dir: "+err.Error(), http.StatusInternalServerError)
		return
	}
	ctx, cancel := s.requestCtx(r)
	defer cancel()
	if err := client.PondDownload(ctx, s.opts.ServerURL, pondID, s.opts.DataDir, req.FileID, outDir, nil); err != nil {
		http.Error(w, "download: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := client.PondInboxAck(ctx, s.opts.ServerURL, pondID, s.opts.DataDir, req.FileID); err != nil {
		http.Error(w, "downloaded, but failed to acknowledge: "+err.Error(), http.StatusInternalServerError)
		return
	}
	s.adjustInboxCount(pondID, -1)
	json.NewEncoder(w).Encode(map[string]string{"out_dir": outDir}) //nolint:errcheck
}

func (s *Server) handlePondInboxDecline(w http.ResponseWriter, r *http.Request) {
	pondID := r.PathValue("pondID")
	var req pondFileRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.FileID == "" {
		http.Error(w, "missing file id", http.StatusBadRequest)
		return
	}
	ctx, cancel := s.requestCtx(r)
	defer cancel()
	if err := client.PondInboxDecline(ctx, s.opts.ServerURL, pondID, s.opts.DataDir, req.FileID); err != nil {
		http.Error(w, "decline: "+err.Error(), http.StatusInternalServerError)
		return
	}
	s.adjustInboxCount(pondID, -1)
	w.WriteHeader(http.StatusOK)
}

// resolveOutDir returns dir unchanged if set, else the default downloads
// directory — shared by regular downloads and inbox accepts.
func resolveOutDir(dir string) (string, error) {
	if dir != "" {
		return dir, nil
	}
	return defaultDownloadsDir()
}
