package service

import "syscall"

// renumbers reports whether path is on an exFAT or FAT disk, which has no
// inodes: Linux numbers its folders anew at every mount.
func renumbers(path string) bool {
	const exfat, fat = 0x2011bab0, 0x4d44
	var st syscall.Statfs_t
	return syscall.Statfs(path, &st) == nil && (uint32(st.Type) == exfat || uint32(st.Type) == fat)
}
