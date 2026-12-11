//go:build windows

package server

// Windows has no POSIX uid/gid, files inherit ACLs from the parent directory.
func fileOwner(path string) (uid, gid int, ok bool) { return 0, 0, false }

func preserveOwner(path string, uid, gid int, ok bool) {}
