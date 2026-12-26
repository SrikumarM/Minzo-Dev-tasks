// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package main

import (
	"io/fs"
	"os"
	"strconv"

	"minzo.dev/plugins/internal/textfile"
)

// foreignOwner names the owner of the file fi at path when it is not the agent's user; empty when it is.
func foreignOwner(_ string, fi fs.FileInfo) (string, error) {
	if uid, _, ok := textfile.Owner(fi); ok && uid != os.Geteuid() {
		return "uid " + strconv.Itoa(uid), nil
	}
	return "", nil
}
