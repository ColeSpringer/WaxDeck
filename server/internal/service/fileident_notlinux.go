//go:build !linux

package service

// renumbers is false where the platform's numbers for such a disk are not
// known to change.
func renumbers(string) bool { return false }
