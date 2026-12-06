package pond

// All storage-permission checks go through these functions so a future
// space (folders, groups, ...) plugs in without touching the request
// handlers that call them.
//
// "shared" is the M3 shared folder. "inbox:<memberID>" is the M4 mail
// room — a member can only ever read their own inbox; there's no
// admin-views-other-inboxes feature in the MVP (explicitly deferred, see
// docs/mvp/MVP_PLAN.md's cut list).

const SpaceShared = "shared"

// InboxSpace returns memberID's mail-room space name.
func InboxSpace(memberID string) string {
	return "inbox:" + memberID
}

// canRead reports whether member can see files in space.
func canRead(settings Settings, space string, member Member) bool {
	switch {
	case space == SpaceShared:
		return settings.SharedEnabled
	case space == InboxSpace(member.MemberID):
		return settings.MailroomEnabled
	default:
		return false
	}
}

// canWrite reports whether member can upload into space.
func canWrite(settings Settings, space string, member Member) bool {
	switch space {
	case SpaceShared:
		return settings.SharedEnabled
	default:
		return false
	}
}

// canSendToMember reports whether sending a mail-room item to recipient is
// currently allowed, and if not, why — mail room must be enabled,
// member-to-member sending must be on, and the recipient must currently
// accept files from other members.
func canSendToMember(settings Settings, recipient Member) (bool, string) {
	if !settings.MailroomEnabled {
		return false, "mail room is disabled"
	}
	if !settings.MemberToMember {
		return false, "member-to-member sending is disabled"
	}
	if !recipient.AcceptsDirect {
		return false, "recipient is not accepting files from other members"
	}
	return true, ""
}

// canDelete reports whether member can delete file, which must already be
// known to belong to a space member can read.
func canDelete(settings Settings, member Member, file File) bool {
	switch file.Space {
	case SpaceShared:
		if !settings.SharedEnabled {
			return false
		}
		return member.IsAdmin || file.UploaderID == member.MemberID
	default:
		return false
	}
}
