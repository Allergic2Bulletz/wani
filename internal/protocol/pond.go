package protocol

// PondSettings is the pond-wide configuration, shared between internal/pond
// (which persists it) and the wire format below (so there's one definition,
// not two that could drift).
type PondSettings struct {
	SharedEnabled      bool  `json:"shared_enabled"`
	MailroomEnabled    bool  `json:"mailroom_enabled"`
	MembersCanInvite   bool  `json:"members_can_invite"`
	MemberToMember     bool  `json:"member_to_member"`
	StorageCapBytes    int64 `json:"storage_cap_bytes"`
	MailroomExpiryDays int   `json:"mailroom_expiry_days"`
}

// Pond request ops (the "op" field of a PondRequest).
const (
	PondOpJoin         = "join"
	PondOpHello        = "hello"
	PondOpFilesList    = "files_list"
	PondOpUpload       = "upload"
	PondOpDownload     = "download"
	PondOpDelete       = "delete"
	PondOpMembersList  = "members_list"
	PondOpInboxAck     = "inbox_ack"
	PondOpInboxDecline = "inbox_decline"
	PondOpEvents       = "events"
)

// Upload targets (the "target" field of a PondRequest for PondOpUpload).
const (
	UploadTargetShared = "shared"
	UploadTargetMember = "member"
)

// PondRequest is the single JSON line a member writes to start a pond
// protocol request on a fresh bidirectional QUIC stream. Fields not used by
// Op are omitted.
type PondRequest struct {
	Op          string `json:"op"`
	PubKey      []byte `json:"pubkey,omitempty"`       // join
	DisplayName string `json:"display_name,omitempty"` // join
	Space       string `json:"space,omitempty"`        // files_list
	Name        string `json:"name,omitempty"`         // upload
	Size        int64  `json:"size,omitempty"`         // upload
	XXHash      uint64 `json:"xxhash,omitempty"`       // upload
	FileID      string `json:"file_id,omitempty"`      // download, delete, inbox_ack, inbox_decline
	Target      string `json:"target,omitempty"`       // upload: "shared" (default) or "member"
	ToMemberID  string `json:"to_member_id,omitempty"` // upload with target "member"
}

// PondFileInfo describes one stored file, as returned by files_list.
type PondFileInfo struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Size         int64  `json:"size"`
	UploaderName string `json:"uploader_name"`
	CreatedAt    int64  `json:"created_at"`
}

// PondFilesListResponse is the pond's reply to a PondOpFilesList request.
type PondFilesListResponse struct {
	OK    bool           `json:"ok"`
	Error string         `json:"error,omitempty"`
	Files []PondFileInfo `json:"files,omitempty"`
}

// PondUploadAck is the pond's first reply to a PondOpUpload request — sent
// before the member streams the file's bytes on the same stream. The pond
// has already checked permissions and the storage cap at this point.
type PondUploadAck struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// PondUploadResult is the pond's second and final reply to a PondOpUpload
// request, sent after it has received, hashed, and stored the bytes.
type PondUploadResult struct {
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
	FileID string `json:"file_id,omitempty"`
}

// PondDownloadAck is the pond's first reply to a PondOpDownload request —
// sent before it streams the file's bytes on the same stream.
type PondDownloadAck struct {
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
	Name   string `json:"name,omitempty"`
	Size   int64  `json:"size,omitempty"`
	XXHash uint64 `json:"xxhash,omitempty"`
}

// PondDeleteResponse is the pond's reply to a PondOpDelete request.
type PondDeleteResponse struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// PondJoinResponse is the pond's reply to a PondOpJoin request.
type PondJoinResponse struct {
	OK         bool         `json:"ok"`
	Error      string       `json:"error,omitempty"`
	MemberID   string       `json:"member_id,omitempty"`
	PondID     string       `json:"pond_id,omitempty"`
	PondName   string       `json:"pond_name,omitempty"`
	PondPubKey []byte       `json:"pond_pubkey,omitempty"`
	Settings   PondSettings `json:"settings,omitempty"`
}

// PondHelloResponse is the pond's reply to a PondOpHello request.
type PondHelloResponse struct {
	OK          bool         `json:"ok"`
	Error       string       `json:"error,omitempty"`
	MemberID    string       `json:"member_id,omitempty"`
	DisplayName string       `json:"display_name,omitempty"`
	IsAdmin     bool         `json:"is_admin,omitempty"`
	Settings    PondSettings `json:"settings,omitempty"`
	InboxCount  int          `json:"inbox_count,omitempty"`
}

// PondMemberInfo describes one pond member, as returned by members_list.
type PondMemberInfo struct {
	MemberID      string `json:"member_id"`
	DisplayName   string `json:"display_name"`
	IsAdmin       bool   `json:"is_admin"`
	AcceptsDirect bool   `json:"accepts_direct"`
}

// PondMembersListResponse is the pond's reply to a PondOpMembersList request.
type PondMembersListResponse struct {
	OK      bool             `json:"ok"`
	Error   string           `json:"error,omitempty"`
	Members []PondMemberInfo `json:"members,omitempty"`
}

// PondInboxAckResponse is the pond's reply to a PondOpInboxAck request.
type PondInboxAckResponse struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// PondInboxDeclineResponse is the pond's reply to a PondOpInboxDecline request.
type PondInboxDeclineResponse struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// Pond event types (the "type" field of a PondEvent).
const PondEventInbox = "inbox"

// PondEvent is one JSON line the pond writes, unprompted, on a connection
// that has sent a PondOpEvents request — it keeps writing these for as long
// as that connection stays open, rather than a single request/response.
type PondEvent struct {
	Type string        `json:"type"`
	File *PondFileInfo `json:"file,omitempty"` // PondEventInbox
}
