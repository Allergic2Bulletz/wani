package protocol

// Message type constants for client→server direction.
const (
	MsgCreateSession  = "create_session"
	MsgJoinSession    = "join_session"
	MsgRelay          = "relay"
	MsgICECandidate   = "ice_candidate"
	MsgICECredentials = "ice_credentials"

	// Pond control-connection messages (sent by the pond host).
	MsgPondRegister     = "pond_register"      // {code: pondID}
	MsgPondInviteCreate = "pond_invite_create" // {code: pondID}

	// Sent by a member wanting to reach a pond.
	MsgPondConnect = "pond_connect" // {code: pondID | invite nameplate}
)

// Message type constants for server→client direction (some overlap with relay).
const (
	MsgSessionCreated = "session_created"
	MsgSessionReady   = "session_ready"
	MsgError          = "error"

	MsgPondRegistered    = "pond_registered"     // ack for pond_register
	MsgPondInviteCreated = "pond_invite_created" // {code: invite nameplate}

	// Pushed to the pond's control connection when a member wants in.
	MsgPondIncoming = "pond_incoming" // {code: session code, kind: "member"|"invite", nameplate}
)

// Pond member-connection kinds, used in pond_incoming's Kind field.
const (
	PondKindMember = "member" // reconnecting known member, mutual TLS
	PondKindInvite = "invite" // first-time join via invite code, SPAKE2
)

// SignalMessage is the wire format for all WebSocket messages.
// Fields are omitted from JSON when empty so the struct serves all message types.
type SignalMessage struct {
	Type      string `json:"type"`
	Code      string `json:"code,omitempty"`
	Payload   []byte `json:"payload,omitempty"`   // base64-encoded by encoding/json
	Message   string `json:"message,omitempty"`   // human-readable error text
	Kind      string `json:"kind,omitempty"`      // pond_incoming: "member" or "invite"
	Nameplate string `json:"nameplate,omitempty"` // pond_incoming: the invite nameplate, if kind == "invite"
}
