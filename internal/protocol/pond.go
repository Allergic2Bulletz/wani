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
	PondOpJoin  = "join"
	PondOpHello = "hello"
)

// PondRequest is the single JSON line a member writes to start a pond
// protocol request on a fresh bidirectional QUIC stream. Fields not used by
// Op are omitted.
type PondRequest struct {
	Op          string `json:"op"`
	PubKey      []byte `json:"pubkey,omitempty"`       // join
	DisplayName string `json:"display_name,omitempty"` // join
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
