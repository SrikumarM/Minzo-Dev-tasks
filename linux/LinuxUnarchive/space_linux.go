// SPDX-License-Identifier: Apache-2.0

package main

import "syscall"

// statFree reads the file system holding dir: the bytes an unprivileged user may still write, its size, its
// block size, and its free and total inodes.
func statFree(dir string) (space, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(dir, &s); err != nil {
		return space{}, err
	}
	bs := uint64(s.Frsize) // the unit of the block counts, as statvfs and df use it
	if bs == 0 {
		bs = uint64(s.Bsize)
	}
	return space{free: s.Bavail * bs, total: s.Blocks * bs, bsize: max(bs, 1), files: s.Files, ffree: s.Ffree}, nil
}
