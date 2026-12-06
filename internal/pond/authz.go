package pond

// All storage-permission checks go through these three functions so a
// future space (folders, groups, the M4 mail room) plugs in without
// touching the request handlers that call them.
//
// Only "shared" is implemented for M3; "inbox:<memberID>" spaces arrive
// in M4.

const SpaceShared = "shared"

// canRead reports whether member can see files in space.
func canRead(settings Settings, space string, member Member) bool {
	switch space {
	case SpaceShared:
		return settings.SharedEnabled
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
