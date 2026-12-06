package pond

import "github.com/Allergic2Bulletz/wani/internal/protocol"

// Settings holds the pond-wide configuration, persisted in the
// pond_settings table. It's the same type sent over the wire in hello/join
// responses (protocol.PondSettings) so there's one definition, not two that
// could drift apart.
type Settings = protocol.PondSettings

// DefaultSettings returns the documented MVP defaults.
func DefaultSettings() Settings {
	return Settings{
		SharedEnabled:      true,
		MailroomEnabled:    true,
		MembersCanInvite:   false,
		MemberToMember:     true,
		StorageCapBytes:    10 * 1024 * 1024 * 1024, // 10 GB
		MailroomExpiryDays: 30,
	}
}
