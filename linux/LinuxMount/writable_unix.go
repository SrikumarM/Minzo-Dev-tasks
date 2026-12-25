// SPDX-License-Identifier: Apache-2.0

//go:build unix

package main

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"minzo.dev/plugins/internal/textfile"
)

// The fstab is replaced through a temporary file in its folder that gets the old file's owner, so the agent's
// user needs write and search rights on the folder and must own the file, unless it is root. Only a refusal
// for rights counts: another error, such as a read-only file system, is left to the write.
func init() {
	writable = func(p string) bool {
		euid := os.Geteuid()
		if euid == 0 {
			return true
		}
		if real, err := filepath.EvalSymlinks(p); err == nil {
			p = real
		}
		if err := syscall.Access(filepath.Dir(p), 0x2|0x1); errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) { // W_OK|X_OK
			return false
		}
		fi, err := os.Stat(p)
		if err != nil {
			return true // a missing file is created with our own owner
		}
		uid, _, ok := textfile.Owner(fi)
		return !ok || uid == euid
	}
}
