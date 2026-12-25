// SPDX-License-Identifier: Apache-2.0

//go:build !linux

package main

import "math"

// statFree has no limit off Linux; the task runs on Linux only, this lets its tests build elsewhere.
func statFree(string) (space, error) {
	return space{free: math.MaxUint64, total: math.MaxUint64, bsize: 1}, nil
}
