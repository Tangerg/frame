package runner

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"github.com/Tangerg/frame/internal/localfile"
	"golang.org/x/sys/windows"
)

func createAuthorityDirectory(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), localfile.PrivateDirectoryMode); err != nil {
		return err
	}
	identity, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	user := identity.User.Sid.String()
	descriptor, err := windows.SecurityDescriptorFromString(fmt.Sprintf("O:%sD:P(A;OICI;FA;;;%s)(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)", user, user))
	if err != nil {
		return err
	}
	attributes := windows.SecurityAttributes{SecurityDescriptor: descriptor}
	attributes.Length = uint32(unsafe.Sizeof(attributes))
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err := windows.CreateDirectory(name, &attributes); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return err
	}
	return nil
}

func verifyAuthorityPath(path string) error {
	identity, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := descriptor.Owner()
	if err != nil {
		return err
	}
	if !owner.Equals(identity.User.Sid) && !owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
		return errors.New("runner: untrusted authority directory owner")
	}
	acl, _, err := descriptor.DACL()
	if err != nil {
		return err
	}
	if acl == nil {
		return errors.New("runner: authority directory requires a private access control list")
	}
	for index := uint32(0); index < uint32(acl.AceCount); index++ {
		var entry *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, index, &entry); err != nil {
			return err
		}
		if entry.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
			continue
		}
		if entry.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return errors.New("runner: unsupported authority directory access rule")
		}
		sid := (*windows.SID)(unsafe.Pointer(&entry.SidStart))
		if !sid.Equals(identity.User.Sid) && !sid.IsWellKnown(windows.WinLocalSystemSid) && !sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
			return errors.New("runner: authority directory grants access to another identity")
		}
	}
	return nil
}

func lockDirectory(root *os.Root) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(root.Name())
	if err != nil {
		return nil, err
	}
	// NTFS shares reads with the rooted handle and denies a second writer or
	// rename of the actual directory for as long as this authority is open.
	handle, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES|windows.FILE_WRITE_DATA,
		windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(handle), root.Name())
	actual, err := file.Stat()
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	original, err := root.Stat(".")
	if err != nil || !os.SameFile(actual, original) {
		return nil, errors.Join(ErrFenced, err, file.Close())
	}
	return file, nil
}
