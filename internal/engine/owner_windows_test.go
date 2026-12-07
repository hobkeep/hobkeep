//go:build windows

package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// grant adds an allow entry for a well-known SID to dir's DACL.
func grant(t *testing.T, dir string, sidType windows.WELL_KNOWN_SID_TYPE) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	sid, err := windows.CreateWellKnownSid(sidType)
	if err != nil {
		t.Fatal(err)
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_READ | windows.GENERIC_WRITE,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       windows.NO_INHERITANCE,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
			TrusteeValue: windows.TrusteeValueFromSID(sid),
		},
	}}, dacl)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
}

func TestSocketDirACL(t *testing.T) {
	// Under the user's temp folder (%LocalAppData%\Temp) the inherited ACL
	// is the user, SYSTEM and Administrators.
	private := filepath.Join(t.TempDir(), "run")
	if err := os.Mkdir(private, 0o700); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Lstat(private)
	if err := checkOwner(private, fi); err != nil {
		t.Fatalf("private folder refused: %v", err)
	}
	ln, err := Listen(filepath.Join(private, "engine.sock"))
	if err != nil {
		t.Fatalf("listen in a private folder: %v", err)
	}
	_ = ln.Close()

	for name, sid := range map[string]windows.WELL_KNOWN_SID_TYPE{
		"Everyone":            windows.WinWorldSid,
		"Users":               windows.WinBuiltinUsersSid,
		"Authenticated Users": windows.WinAuthenticatedUserSid,
	} {
		dir := filepath.Join(t.TempDir(), "open")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		grant(t, dir, sid)
		fi, _ := os.Lstat(dir)
		if err := checkOwner(dir, fi); err == nil || !strings.Contains(err.Error(), "grants access") {
			t.Errorf("%s: %v", name, err)
		}
		if ln, err := Listen(filepath.Join(dir, "engine.sock")); err == nil {
			_ = ln.Close()
			t.Errorf("%s: Listen accepted the folder", name)
		}
	}
}
