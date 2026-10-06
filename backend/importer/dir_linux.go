//go:build linux

package importer

import (
	"errors"
	"fmt"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// workdir is <dir> for one import: its resolved path, an O_DIRECTORY fd of it
// (the lock's and every rename's anchor) and, from step 7, .import's fd.
type workdir struct {
	path     string
	fd       int
	importFD int
}

func platformCheck() error { return nil }

// checkWritable is access(W_OK|X_OK): the importer creates and renames
// entries in <dir>.
func checkWritable(path string) error { return unix.Access(path, unix.W_OK|unix.X_OK) }

func openWorkdir(path string) (*workdir, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, sysErr("open "+path, err)
	}
	return &workdir{path: path, fd: fd, importFD: -1}, nil
}

// close releases both fds; closing <dir>'s fd releases the lock.
func (w *workdir) close() {
	if w.importFD >= 0 {
		_ = unix.Close(w.importFD)
	}
	_ = unix.Close(w.fd)
}

// lock is design §2.1 step 3 (D66-imp-d, IMP-d): flock(LOCK_EX|LOCK_NB) on
// <dir>'s own fd — no lock file, held until exit, dropped by the kernel when
// the process dies. Busy is the only error wrapping os.ErrExist.
func (w *workdir) lock() error {
	err := unix.Flock(w.fd, unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return busyError(w.path)
	}
	return sysErr("lock "+w.path, err)
}

// makeImport is design §2.1 step 7: mkdir .import (0750), open it
// O_DIRECTORY|O_NOFOLLOW, and probe RENAME_NOREPLACE inside it, so a
// filesystem without renameat2 is named before any work.
func (w *workdir) makeImport() error {
	p := filepath.Join(w.path, importDirName)
	if err := unix.Mkdirat(w.fd, importDirName, 0o750); err != nil {
		return sysErr("create "+p, err)
	}
	fd, err := unix.Openat(w.fd, importDirName, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return sysErr("open "+p, err)
	}
	w.importFD = fd
	pfd, err := unix.Openat(fd, ".probe", unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC, 0o640)
	if err != nil {
		return sysErr("probe "+p, err)
	}
	_ = unix.Close(pfd)
	if err := unix.Renameat2(fd, ".probe", fd, ".probe2", unix.RENAME_NOREPLACE); err != nil {
		if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) {
			return fmt.Errorf("the filesystem of %s does not support renameat2(RENAME_NOREPLACE), which drr import srr needs to publish without overwriting", w.path)
		}
		return sysErr("probe "+p, err)
	}
	return sysErr("probe "+p, unix.Unlinkat(fd, ".probe2", 0))
}

// publish is design §2.1 steps 10–17 (D66-imp-e). committed is true once
// drr.db has been renamed into <dir> (step 16, the commit point): an error
// after it leaves a complete store. hook, when set, runs right after each
// action succeeds; its error is returned at once, with no cleanup, which
// leaves <dir> exactly as a crash at that point would.
func (w *workdir) publish(closer func() error, hook func(string) error) (warnings []string, committed bool, err error) {
	done := func(label string) error {
		if hook == nil {
			return nil
		}
		return hook(label)
	}
	if err := closer(); err != nil {
		return nil, false, fmt.Errorf("close the import's store: %w", err)
	}
	if err := done(hookClosed); err != nil {
		return nil, false, err
	}
	for _, name := range []string{dbName + "-wal", dbName + "-shm"} {
		var st unix.Stat_t
		err := unix.Fstatat(w.importFD, name, &st, unix.AT_SYMLINK_NOFOLLOW)
		if err == nil {
			return nil, false, fmt.Errorf("%s remains after closing the store: drr.db alone is not the whole database, so it is not published", name)
		}
		if !errors.Is(err, unix.ENOENT) {
			return nil, false, sysErr("stat "+name, err)
		}
	}
	if err := done(hookWALChecked); err != nil {
		return nil, false, err
	}
	if err := unix.Syncfs(w.fd); err != nil {
		return nil, false, sysErr("syncfs "+w.path, err)
	}
	if err := done(hookSynced); err != nil {
		return nil, false, err
	}
	var at, own unix.Stat_t
	if err := unix.Fstatat(w.fd, importDirName, &at, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, false, sysErr("stat "+importDirName, err)
	}
	if err := unix.Fstat(w.importFD, &own); err != nil {
		return nil, false, sysErr("fstat "+importDirName, err)
	}
	if at.Dev != own.Dev || at.Ino != own.Ino {
		return nil, false, fmt.Errorf("%s was replaced during the import: something else wrote to %s; nothing was published",
			filepath.Join(w.path, importDirName), w.path)
	}
	if err := done(hookIdentity); err != nil {
		return nil, false, err
	}
	for _, m := range []struct{ name, label string }{{packsName, hookPacksMoved}, {assetsName, hookAssetsMoved}} {
		if err := unix.Renameat2(w.importFD, m.name, w.fd, m.name, unix.RENAME_NOREPLACE); err != nil {
			return nil, false, sysErr("publish "+m.name, err)
		}
		if err := done(m.label); err != nil {
			return nil, false, err
		}
	}
	if err := unix.Fsync(w.fd); err != nil {
		return nil, false, sysErr("fsync "+w.path, err)
	}
	if err := done(hookDirSynced); err != nil {
		return nil, false, err
	}
	if err := unix.Renameat2(w.importFD, dbName, w.fd, dbName, unix.RENAME_NOREPLACE); err != nil {
		return nil, false, sysErr("publish "+dbName, err)
	}
	if err := done(hookDBMoved); err != nil {
		return nil, true, err
	}
	if err := unix.Fsync(w.fd); err != nil {
		warnings = append(warnings, fmt.Sprintf("fsync %s after publishing drr.db: %v", w.path, err))
	}
	if err := unix.Unlinkat(w.fd, importDirName, unix.AT_REMOVEDIR); err != nil {
		warnings = append(warnings, fmt.Sprintf("the import is published, but the empty %s could not be removed (%v): rmdir it",
			filepath.Join(w.path, importDirName), err))
	} else if err := unix.Fsync(w.fd); err != nil {
		warnings = append(warnings, fmt.Sprintf("fsync %s after removing .import: %v", w.path, err))
	}
	return warnings, true, done(hookDone)
}
