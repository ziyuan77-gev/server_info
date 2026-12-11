//go:build unix

package server

import (
	"os"
	"syscall"
)

// fileOwner returns the current uid/gid of path so a rewrite can keep them.
func fileOwner(path string) (uid, gid int, ok bool) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, 0, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return int(st.Uid), int(st.Gid), true
}

// preserveOwner restores ownership after an atomic rewrite. Only root can
// change owners, which is exactly the `sudo token create` case we care about.
func preserveOwner(path string, uid, gid int, ok bool) {
	if !ok || os.Geteuid() != 0 {
		return
	}
	_ = os.Chown(path, uid, gid)
}
