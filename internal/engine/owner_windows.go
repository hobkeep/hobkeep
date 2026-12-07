//go:build windows

package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// checkOwner is the Windows counterpart of the POSIX 0700 check. The
// socket folder must be owned by this user (or Administrators), and every
// access-allowed entry in its DACL must be for this user, SYSTEM,
// Administrators or CREATOR OWNER. Anything granting Everyone, Users,
// Authenticated Users or another account is refused, as is a NULL DACL
// (which grants everyone everything).
func checkOwner(dir string, _ fs.FileInfo) error {
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("socket directory %s: reading its ACL: %w", dir, err)
	}
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	return checkACL(dir, sd, tu.User.Sid)
}

func checkACL(dir string, sd *windows.SECURITY_DESCRIPTOR, user *windows.SID) error {
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return err
	}
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return err
	}
	creator, err := windows.CreateWellKnownSid(windows.WinCreatorOwnerSid)
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return fmt.Errorf("socket directory %s has no owner", dir)
	}
	if !owner.Equals(user) && !owner.Equals(admins) {
		return fmt.Errorf("socket directory %s is owned by %s, not this user", dir, sidName(owner))
	}
	dacl, _, err := sd.DACL()
	if errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) || (err == nil && dacl == nil) {
		return fmt.Errorf("socket directory %s has no DACL: everyone has full access", dir)
	}
	if err != nil {
		return err
	}
	var bad []string
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return err
		}
		switch ace.Header.AceType {
		case aceAllowed, aceAllowedCallback:
		case aceDenied, aceDeniedObject, aceDeniedCallback, aceDeniedCallbackObject:
			continue // deny entries only narrow access
		default:
			bad = append(bad, fmt.Sprintf("an entry of type %d", ace.Header.AceType))
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart)) // #nosec G103 -- the SID starts at SidStart, per the ACE layout
		if sid.Equals(user) || sid.Equals(system) || sid.Equals(admins) || sid.Equals(creator) {
			continue
		}
		bad = append(bad, sidName(sid))
	}
	if len(bad) > 0 {
		return fmt.Errorf("socket directory %s grants access to %s; only this user, SYSTEM and Administrators may have it", dir, strings.Join(bad, ", "))
	}
	return nil
}

// ACE types (winnt.h). Allowed and denied are the only kinds a file DACL
// should hold; anything else is refused rather than guessed at.
const (
	aceAllowed              = windows.ACCESS_ALLOWED_ACE_TYPE
	aceDenied               = windows.ACCESS_DENIED_ACE_TYPE
	aceDeniedObject         = 6
	aceAllowedCallback      = 9
	aceDeniedCallback       = 10
	aceDeniedCallbackObject = 12
)

func sidName(s *windows.SID) string {
	if acct, dom, _, err := s.LookupAccount(""); err == nil {
		if dom != "" {
			return dom + `\` + acct
		}
		return acct
	}
	return s.String()
}

func checkGroup(string, fs.FileInfo, int) error { return nil }
