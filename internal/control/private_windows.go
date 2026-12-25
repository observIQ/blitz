//go:build windows

package control

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	errRefusedConnection = windows.WSAECONNREFUSED
	errLocked            = windows.ERROR_LOCK_VIOLATION
)

// tryLock locks file until it is closed. It returns errLocked if another open file has the lock.
func tryLock(file *os.File) error {
	return windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, new(windows.Overlapped))
}

// userDir returns the default directory of the socket.
func userDir() (string, error) {
	dir, err := os.UserCacheDir()
	return filepath.Join(dir, "blitz"), err
}

func currentUser() (*windows.SID, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	return user.User.Sid, nil
}

// makePrivate creates dir for this user and the system alone, if it is not there. The
// permission bits of Go mean nothing on Windows, so it has an access list of its own from
// the start, which does not inherit from the directory above.
func makePrivate(dir string) error {
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return err
	}
	user, err := currentUser()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;" + user.String() + ")")
	if err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	attributes := &windows.SecurityAttributes{SecurityDescriptor: sd}
	attributes.Length = uint32(unsafe.Sizeof(*attributes))
	if err := windows.CreateDirectory(name, attributes); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return err
	}
	return nil
}

// checkPrivate returns an error if the access list of dir lets in anybody but this user,
// the administrators and the system, who can open everything anyway.
func checkPrivate(dir string, _ fs.FileInfo) error {
	user, err := currentUser()
	if err != nil {
		return err
	}
	allowed := []*windows.SID{user}
	for _, known := range []windows.WELL_KNOWN_SID_TYPE{windows.WinLocalSystemSid, windows.WinBuiltinAdministratorsSid} {
		sid, err := windows.CreateWellKnownSid(known)
		if err != nil {
			return err
		}
		allowed = append(allowed, sid)
	}
	isAllowed := func(sid *windows.SID) bool {
		for _, a := range allowed {
			if a.Equals(sid) {
				return true
			}
		}
		return false
	}
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	if !isAllowed(owner) {
		return fmt.Errorf("%s belongs to another user", dir)
	}
	list, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if list == nil {
		return fmt.Errorf("%s has no access list, so everybody can open it", dir)
	}
	for i := range uint32(list.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(list, i, &ace); err != nil {
			return err
		}
		switch ace.Header.AceType {
		case windows.ACCESS_DENIED_ACE_TYPE:
			continue
		case windows.ACCESS_ALLOWED_ACE_TYPE:
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart)) // #nosec G103 -- the layout that Windows documents
			// The rights that the creator of a file gets are this user's here.
			if isAllowed(sid) || sid.IsWellKnown(windows.WinCreatorOwnerSid) {
				continue
			}
			return fmt.Errorf("its access list lets in %s: %s", sid, dir)
		default:
			return fmt.Errorf("%s has an access list with entries that Blitz does not know", dir)
		}
	}
	return nil
}

// restrict does nothing, since the socket inherits the access list of its directory.
func restrict(string) error { return nil }

// readableByAll is always false, since the permission bits mean nothing here.
func readableByAll(string) bool { return false }
