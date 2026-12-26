// SPDX-License-Identifier: Apache-2.0

//go:build windows

package main

import (
	"errors"
	"io/fs"

	"golang.org/x/sys/windows"
)

// foreignOwner names the owner of the file at path when it is not the agent's account, nor SYSTEM, nor
// Administrators for an elevated agent (which owns what it makes); empty when it is one of them.
func foreignOwner(path string, _ fs.FileInfo) (string, error) {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if errors.Is(err, windows.ERROR_NOT_SUPPORTED) {
		return "", nil // a volume without owners, such as FAT
	}
	if err != nil {
		return "", err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return "", err
	}
	me, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	if owner == nil || owner.Equals(me.User.Sid) || owner.IsWellKnown(windows.WinLocalSystemSid) {
		return "", nil
	}
	if owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
		if in, err := windows.Token(0).IsMember(owner); err == nil && in {
			return "", nil
		}
	}
	return owner.String(), nil
}
